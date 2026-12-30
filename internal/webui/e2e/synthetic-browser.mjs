import assert from "node:assert/strict";
import { spawn, execFileSync } from "node:child_process";
import { mkdtempSync, mkdirSync, rmSync } from "node:fs";
import os from "node:os";
import path from "node:path";
import { firefox } from "playwright";

const fixtureBinary = process.env.PVD_SYNTHETIC_FIXTURE_BINARY;
const screenshotDirectory = process.env.PVD_E2E_SCREENSHOTS;
assert.ok(fixtureBinary, "synthetic fixture binary path is required");
assert.ok(screenshotDirectory, "browser screenshot directory is required");

const fixtureProcess = spawn(fixtureBinary, [], { stdio: ["ignore", "pipe", "inherit"] });
let browserContext;
let profileDirectory;

function waitForFixture(processHandle) {
	return new Promise((resolve, reject) => {
		let output = "";
		let ready = false;
		processHandle.stdout.on("data", (chunk) => {
			output += chunk.toString("utf8");
			const lineEnd = output.indexOf("\n");
			if (lineEnd < 0 || ready) return;
			ready = true;
			try {
				resolve(JSON.parse(output.slice(0, lineEnd)));
			} catch {
				reject(new Error("synthetic fixture returned invalid readiness data"));
			}
		});
		processHandle.once("error", () => reject(new Error("synthetic fixture could not start")));
		processHandle.once("exit", (code) => {
			if (!ready) reject(new Error(`synthetic fixture exited before readiness (${code})`));
		});
	});
}

async function main() {
	const fixture = await waitForFixture(fixtureProcess);
	assert.match(fixture.url, /^https:\/\/127\.0\.0\.1:\d+$/);
	assert.match(fixture.credential_id, /^[0-9a-f]{32}$/);
	assert.ok(fixture.password.length >= 15);
	assert.ok(fixture.root_certificate_path);

	profileDirectory = mkdtempSync(path.join(os.tmpdir(), "pvd-firefox-profile-"));
	execFileSync("certutil", ["-N", "-d", `sql:${profileDirectory}`, "--empty-password"], { stdio: "ignore" });
	execFileSync(
		"certutil",
		[
			"-A",
			"-d",
			`sql:${profileDirectory}`,
			"-n",
			"Punto de Venta synthetic CA",
			"-t",
			"C,,",
			"-i",
			fixture.root_certificate_path,
		],
		{ stdio: "ignore" },
	);

	mkdirSync(screenshotDirectory, { recursive: true });
	browserContext = await firefox.launchPersistentContext(profileDirectory, {
		headless: true,
		ignoreHTTPSErrors: false,
		viewport: { width: 1440, height: 900 },
		firefoxUserPrefs: {
			"signon.rememberSignons": false,
			"signon.autofillForms": false,
			"browser.shell.checkDefaultBrowser": false,
			"toolkit.telemetry.reportingpolicy.firstRun": false,
		},
	});
	const page = browserContext.pages()[0] ?? (await browserContext.newPage());
	const pageErrors = [];
	const apiStatuses = [];
	const failedRequests = [];
	const browserConsoleErrors = [];
	const externalRequests = [];
	const expectedOrigin = new URL(fixture.url).origin;
	page.on("pageerror", (error) => pageErrors.push(error.message));
	page.on("response", (response) => {
		const url = new URL(response.url());
		if (url.origin === expectedOrigin && url.pathname.startsWith("/api/")) {
			apiStatuses.push(`${response.request().method()} ${url.pathname} ${response.status()}`);
		}
	});
	page.on("requestfailed", (request) => {
		const url = new URL(request.url());
		failedRequests.push(`${request.method()} ${url.pathname}: ${request.failure()?.errorText ?? "request failed"}`);
	});
	page.on("console", (message) => {
		if (message.type() === "error") browserConsoleErrors.push(message.text());
	});
	page.on("request", (request) => {
		if (new URL(request.url()).origin !== expectedOrigin) externalRequests.push(new URL(request.url()).origin);
	});

	const response = await page.goto(fixture.url, { waitUntil: "networkidle" });
	assert.equal(response?.status(), 200, "the trusted browser should load the synthetic HTTPS page");
	await page.getByRole("heading", { name: "Consulta el catálogo local" }).waitFor({ state: "visible" });
	await page.screenshot({ path: path.join(screenshotDirectory, "login-screen.png"), fullPage: true });
	await page.keyboard.press("Tab");
	await page.keyboard.press("Tab");
	assert.equal(await page.evaluate(() => document.activeElement?.id), "credential-id", "keyboard focus should reach the first credential field");
	assert.equal(await page.locator("#credential-id").evaluate((input) => getComputedStyle(input).outlineStyle), "solid");
	await page.getByLabel("Identificador de acceso").fill(fixture.credential_id);
	await page.getByLabel("Contraseña").fill("incorrect synthetic password");
	const loginButton = page.getByRole("button", { name: "Iniciar sesión" });
	if (!(await loginButton.isEnabled())) {
		throw new Error(`login form is disabled; API statuses: ${apiStatuses.join(", ")}; page errors: ${pageErrors.join("; ")}`);
	}
	const formState = await page.locator("form").evaluate((form) => ({
		valid: form.checkValidity(),
		method: form.method.toUpperCase(),
		action: new URL(form.action).pathname,
		fields: Array.from(form.elements).flatMap((element) => {
			if (!(element instanceof HTMLInputElement)) return [];
			return [{
				name: element.name,
				valid: element.validity.valid,
				valueLength: element.value.length,
				valueMissing: element.validity.valueMissing,
				patternMismatch: element.validity.patternMismatch,
				tooLong: element.validity.tooLong,
			}];
		}),
	}));
	if (!formState.valid || formState.method !== "POST" || formState.action !== "/api/login") {
		throw new Error(`login form contract failed: ${JSON.stringify(formState)}`);
	}
	const rejectedLoginResponse = page.waitForResponse(
		(response) => new URL(response.url()).pathname === "/api/login" && response.request().method() === "POST",
		{ timeout: 5000 },
	);
	await loginButton.click();
	let rejectedStatus;
	try {
		rejectedStatus = (await rejectedLoginResponse).status();
	} catch {
		throw new Error(
			`login request produced no response; API statuses: ${apiStatuses.join(", ")}; failed requests: ${failedRequests.join("; ")}; browser errors: ${browserConsoleErrors.join("; ")}; page errors: ${pageErrors.join("; ")}`,
		);
	}
	if (rejectedStatus !== 401) throw new Error(`invalid synthetic credentials returned HTTP ${rejectedStatus}`);
	await page.getByText("No se pudo iniciar sesión. Revisa el identificador y la contraseña.").waitFor({ state: "visible" });
	await page.getByLabel("Contraseña").fill(fixture.password);
	await page.getByRole("button", { name: "Iniciar sesión" }).click();
	await page.getByRole("heading", { name: "Catálogo" }).waitFor({ state: "visible" });
	await page.getByRole("heading", { name: "Agua de jamaica" }).waitFor({ state: "visible" });

	const agua = page.locator(".product-row", { hasText: "Agua de jamaica" });
	assert.match(await agua.locator(".product-price").innerText(), /MXN\s+47\.50/);
	const cookies = await browserContext.cookies(fixture.url);
	const sessionCookie = cookies.find((cookie) => cookie.name === "__Host-pvd_session");
	assert.ok(sessionCookie, "login should issue the protected session cookie");
	assert.equal(sessionCookie.secure, true);
	assert.equal(sessionCookie.httpOnly, true);
	assert.equal(sessionCookie.sameSite, "Strict");
	assert.equal(sessionCookie.path, "/");
	assert.equal(await page.evaluate(() => document.cookie), "", "the HttpOnly session cookie must be hidden from JavaScript");
	assert.deepEqual(await page.evaluate(() => [localStorage.length, sessionStorage.length]), [0, 0]);
	const rejectedMutation = await page.evaluate(async () => {
		const response = await fetch("/api/catalog/mutations", { method:"POST", credentials:"same-origin", headers:{"Content-Type":"application/json","X-CSRF-Token":"invalid-synthetic-csrf"}, body:JSON.stringify({operation:"category.create",idempotency_key:"invalid-csrf",name:"No debe crearse"}) });
		return response.status;
	});
	assert.equal(rejectedMutation,403,"catalog mutation must reject invalid CSRF before processing");
	await page.screenshot({ path: path.join(screenshotDirectory, "desktop-catalog.png"), fullPage: true });
	await page.getByLabel("Nombre", { exact: true }).first().fill("Categoría Firefox");
	await page.getByRole("button", { name: "Crear categoría" }).click();
	await page.getByRole("button", { name: "Categoría Firefox" }).waitFor({ state: "visible" });
	await page.screenshot({ path: path.join(screenshotDirectory, "catalog-category-created.png"), fullPage: true });
	await page.getByLabel("Nombre", { exact: true }).nth(1).fill("Producto Firefox");
	await page.getByLabel("Categoría", { exact: true }).selectOption({ label: "Categoría Firefox" });
	await page.getByLabel("Precio inicial (MXN)").fill("0.00");
	await page.getByRole("button", { name: "Crear producto" }).click();
	await page.getByRole("heading", { name: "Producto Firefox" }).waitFor({ state: "visible" });
	const createdRow = page.locator(".product-row", { hasText: "Producto Firefox" });
	assert.match(await createdRow.locator(".product-price").innerText(), /MXN\s+0\.00/);
	await page.screenshot({ path: path.join(screenshotDirectory, "catalog-product-created.png"), fullPage: true });
	page.once("dialog", (dialog) => dialog.accept("Producto Firefox editado"));
	await createdRow.getByRole("button", { name: "Editar nombre/categoría" }).click();
	await page.getByRole("heading", { name: "Producto Firefox editado" }).waitFor({ state: "visible" });
	await page.screenshot({ path: path.join(screenshotDirectory, "catalog-product-edited.png"), fullPage: true });
	const editedRow = page.locator(".product-row", { hasText: "Producto Firefox editado" });
	await editedRow.getByRole("button", { name: "Archivar" }).click();
	await page.getByRole("heading", { name: "Producto Firefox editado" }).waitFor({ state: "detached" });
	await page.getByRole("button", { name: "Archivados" }).click();
	await page.getByRole("heading", { name: "Producto Firefox editado" }).waitFor({ state: "visible" });
	await page.screenshot({ path: path.join(screenshotDirectory, "catalog-product-archived.png"), fullPage: true });
	await page.getByRole("button", { name: "Activos" }).click();

	await page.getByRole("button", { name: "Panadería" }).click();
	await page.getByRole("heading", { name: "Concha" }).waitFor({ state: "visible" });
	assert.equal(await page.getByRole("heading", { name: "Agua de jamaica" }).isVisible(), false);
	await page.getByRole("button", { name: "Todos los productos" }).click();
	const search = page.getByPlaceholder("Ej. Café de olla");
	await search.fill("producto inexistente");
	await page.getByText("No hay productos que coincidan con la búsqueda.").waitFor({ state: "visible" });
	await search.fill("café");
	await page.getByRole("heading", { name: "Café de olla" }).waitFor({ state: "visible" });
	assert.equal(await page.getByRole("heading", { name: "Concha" }).isVisible(), false);
	await page.getByRole("button", { name: "Todos los productos" }).click();
	await search.fill("");
	await page.setViewportSize({ width: 390, height: 844 });
	await page.screenshot({ path: path.join(screenshotDirectory, "mobile-catalog.png"), fullPage: true });
	assert.equal(
		await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth),
		true,
		"the mobile catalog should not overflow horizontally",
	);

	await search.fill("café");
	await browserContext.clearCookies({ name: "__Host-pvd_session" });
	await page.getByRole("button", { name: "Actualizar catálogo" }).click();
	await page.getByText("La sesión terminó. Vuelve a iniciar sesión para consultar el catálogo.").waitFor({ state: "visible" });
	await page.screenshot({ path: path.join(screenshotDirectory, "expired-session.png"), fullPage: true });
	await page.getByLabel("Contraseña").fill(fixture.password);
	await page.getByRole("button", { name: "Iniciar sesión" }).click();
	await page.getByRole("heading", { name: "Catálogo" }).waitFor({ state: "visible" });
	await page.getByRole("heading", { name: "Concha" }).waitFor({ state: "visible" });

	await page.getByRole("button", { name: "Cerrar sesión" }).click();
	await page.getByRole("heading", { name: "Iniciar sesión" }).waitFor({ state: "visible" });
	assert.equal((await browserContext.cookies(fixture.url)).some((cookie) => cookie.name === "__Host-pvd_session"), false);
	assert.deepEqual(pageErrors, [], "the browser should not report application errors");
	assert.deepEqual(externalRequests, [], "the synthetic UI must not load third-party resources");
}

try {
	await main();
	console.log("Synthetic Firefox flow passed: trusted HTTPS, login, authorized catalog, responsive view, logout.");
} catch (error) {
	console.error(error instanceof Error ? error.message : "synthetic browser test failed");
	process.exitCode = 1;
} finally {
	if (browserContext) await browserContext.close();
	if (profileDirectory) rmSync(profileDirectory, { recursive: true, force: true });
	if (fixtureProcess.pid && fixtureProcess.exitCode === null && fixtureProcess.signalCode === null) {
		fixtureProcess.kill("SIGINT");
		if (fixtureProcess.exitCode === null && fixtureProcess.signalCode === null) {
			const code = await new Promise((resolve) => fixtureProcess.once("exit", resolve));
			if (code !== 0) throw new Error(`synthetic fixture did not shut down cleanly (${code})`);
		}
	}
}
