import assert from "node:assert/strict";
import { spawn, execFileSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import https from "node:https";
import os from "node:os";
import path from "node:path";
import { firefox } from "playwright";

const binary = process.env.PVD_SYNTHETIC_FIXTURE_BINARY;
const screenshots = process.env.PVD_E2E_SCREENSHOTS;
assert.ok(binary && screenshots);
const child = spawn(binary, [], { stdio: ["pipe", "pipe", "inherit"] });
let browserContext;
let profile;
function ready() {
	return new Promise((resolve, reject) => {
		let data = "";
		child.stdout.on("data", chunk => {
			data += chunk.toString();
			const newline = data.indexOf("\n");
			if (newline >= 0) { try { resolve(JSON.parse(data.slice(0, newline))); } catch { reject(new Error("invalid fixture readiness")); } }
		});
		child.once("error", reject);
		child.once("exit", code => reject(new Error(`fixture exited before readiness (${code})`)));
	});
}
function request(fixture, endpoint, { method = "GET", cookie, csrf, body } = {}) {
	return new Promise((resolve, reject) => {
		const url = new URL(endpoint, fixture.url);
		const headers = { Origin: url.origin, "Cache-Control": "no-store" };
		if (cookie) headers.Cookie = cookie;
		if (csrf) headers["X-CSRF-Token"] = csrf;
		const payload = body === undefined ? undefined : JSON.stringify(body);
		if (payload) { headers["Content-Type"] = "application/json"; headers["Content-Length"] = Buffer.byteLength(payload); }
		const req = https.request(url, { method, headers, ca: readFileSync(fixture.root_certificate_path), rejectUnauthorized: true }, res => {
			const chunks = [];
			res.on("data", chunk => chunks.push(chunk));
			res.on("end", () => resolve({ status: res.statusCode, headers: res.headers, body: Buffer.concat(chunks).toString() }));
		});
		req.on("error", reject); req.end(payload);
	});
}
try {
	const fixture = await ready();
	child.stdin.write("seed-preparation-workspace\n");
	profile = mkdtempSync(path.join(os.tmpdir(), "pvd-prep-firefox-"));
	execFileSync("certutil", ["-N", "-d", `sql:${profile}`, "--empty-password"], { stdio: "ignore" });
	execFileSync("certutil", ["-A", "-d", `sql:${profile}`, "-n", "PVD synthetic CA", "-t", "C,,", "-i", fixture.root_certificate_path], { stdio: "ignore" });
	browserContext = await firefox.launchPersistentContext(profile, { headless: true, ignoreHTTPSErrors: false, viewport: { width: 1440, height: 900 }, firefoxUserPrefs: { "signon.rememberSignons": false, "signon.autofillForms": false } });
	const page = browserContext.pages()[0] ?? await browserContext.newPage();
	await page.goto(fixture.url);
	await page.getByLabel("Identificador de acceso").fill(fixture.credential_id);
	await page.getByLabel("Contraseña").fill(fixture.password);
	await page.getByRole("button", { name: "Iniciar sesión" }).click();
	await page.getByRole("heading", { name: "Agua de jamaica" }).waitFor({ timeout: 12000 });
	await page.getByRole("button", { name: "Estación de preparación" }).click();
	await page.getByRole("heading", { name: "Estación de preparación" }).waitFor();
	await page.getByRole("heading", { name: /Café|Agua|Té|Chocolate|producto/i }).waitFor({ timeout: 12000 });
	const card = page.locator(".prep-card").first();
	assert.match(await card.innerText(), /Pendiente/);
	await page.screenshot({ path: path.join(screenshots, "preparation-station-desktop.png"), fullPage: true });
	await page.setViewportSize({ width: 390, height: 844 });
	assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true, "compact station view must not overflow");
	await page.screenshot({ path: path.join(screenshots, "preparation-station-mobile.png"), fullPage: true });
	await card.getByRole("button", { name: "Aceptar preparación" }).click();
	await card.getByText("En preparación", { exact: true }).waitFor();
	await card.getByRole("button", { name: "Marcar preparada" }).click();
	await card.getByText("Preparada · tarea cerrada", { exact: true }).waitFor();
	assert.equal(await card.getByRole("button", { name: /preparación|preparada/i }).count(), 0, "prepared state is terminal in the browser UI");

	const foreignBootstrap = await request(fixture, "/api/csrf");
	const foreignLogin = await request(fixture, "/api/login", { method: "POST", csrf: JSON.parse(foreignBootstrap.body).csrf_token, body: { credential_id: fixture.read_only_credential_id, password: fixture.read_only_password } });
	assert.equal(foreignLogin.status, 200);
	const foreignCookie = foreignLogin.headers["set-cookie"].find(value => value.startsWith("__Host-pvd_session=")).split(";", 1)[0];
	const foreignSession = { cookie: foreignCookie, csrf: JSON.parse(foreignLogin.body).csrf_token };
	assert.equal((await request(fixture, "/api/preparation/stations", foreignSession)).status, 403, "other identity without explicit read grant sees no station");
	const guessed = await request(fixture, "/api/preparation/queue?station_id=00000000000000000000000000000000", foreignSession);
	assert.equal(guessed.status, 403, "guessed station ID does not disclose queue");
	console.log("PASS: trusted Firefox station queue, strict pending→in progress→prepared UI, desktop/mobile fit; second fixture identity denied stations and guessed queue.");
} catch (error) {
	console.error(error instanceof Error ? error.message : "station Firefox test failed");
	process.exitCode = 1;
} finally {
	if (browserContext) await browserContext.close();
	if (profile) rmSync(profile, { recursive: true, force: true });
	if (child.exitCode === null && child.signalCode === null) {
		child.kill("SIGINT");
		await new Promise(resolve => child.once("exit", resolve));
	}
}
