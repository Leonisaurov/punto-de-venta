import assert from "node:assert/strict";
import { spawn, execFileSync } from "node:child_process";
import { mkdtempSync, mkdirSync, readFileSync, rmSync } from "node:fs";
import https from "node:https";
import os from "node:os";
import path from "node:path";
import { firefox } from "playwright";

const fixtureBinary = process.env.PVD_SYNTHETIC_FIXTURE_BINARY;
const screenshotDirectory = process.env.PVD_E2E_SCREENSHOTS;
assert.ok(fixtureBinary, "synthetic fixture binary path is required");
assert.ok(screenshotDirectory, "browser screenshot directory is required");

const fixtureProcess = spawn(fixtureBinary, [], { stdio: ["pipe", "pipe", "inherit"] });
let browserContext;
let profileDirectory;

async function launchTrustedFirefoxContext(fixture) {
	const profile = mkdtempSync(path.join(os.tmpdir(), "pvd-firefox-profile-"));
	execFileSync("certutil", ["-N", "-d", `sql:${profile}`, "--empty-password"], { stdio: "ignore" });
	execFileSync("certutil", ["-A", "-d", `sql:${profile}`, "-n", "Punto de Venta synthetic CA", "-t", "C,,", "-i", fixture.root_certificate_path], { stdio: "ignore" });
	try {
		const context = await firefox.launchPersistentContext(profile, {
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
		return { context, profile };
	} catch (error) {
		rmSync(profile, { recursive: true, force: true });
		throw error;
	}
}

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

// Independent cookie jars share the same verified loopback HTTPS server,
// without starting extra browser processes. Firefox exercises the open page;
// these clients prove simultaneous server-side sessions in both shift scopes.
function fixtureRequest(fixture, pathname, { method = "GET", cookie, csrf, body } = {}) {
	return new Promise((resolve, reject) => {
		const url = new URL(pathname, fixture.url);
		assert.equal(url.origin, new URL(fixture.url).origin);
		const headers = { Origin: url.origin, "Cache-Control": "no-store" };
		if (cookie) headers.Cookie = cookie;
		if (csrf) headers["X-CSRF-Token"] = csrf;
		const payload = body === undefined ? undefined : JSON.stringify(body);
		if (payload !== undefined) {
			headers["Content-Type"] = "application/json";
			headers["Content-Length"] = Buffer.byteLength(payload);
		}
		const request = https.request(url, {
			method, headers, ca: readFileSync(fixture.root_certificate_path),
			rejectUnauthorized: true, timeout: 5000,
		}, (response) => {
			const chunks = [];
			response.on("data", (chunk) => chunks.push(chunk));
			response.on("error", reject);
			response.on("end", () => {
				try {
					assert.match(response.headers["cache-control"] ?? "", /no-store/);
					const content = Buffer.concat(chunks).toString("utf8");
					if (response.statusCode >= 500) process.stderr.write(`synthetic HTTPS fixture ${method} ${url.pathname} ${response.statusCode}: ${content}\n`);
					resolve({ status: response.statusCode, headers: response.headers,
						json: response.headers["content-type"]?.includes("application/json") ? JSON.parse(content) : null });
				} catch (error) { reject(error); }
			});
		});
		request.on("timeout", () => request.destroy(new Error("synthetic HTTPS request timed out")));
		request.on("error", reject);
		request.end(payload);
	});
}

async function fixtureLogin(fixture, credentialID, password) {
	const bootstrap = await fixtureRequest(fixture, "/api/csrf");
	assert.equal(bootstrap.status, 200);
	const result = await fixtureRequest(fixture, "/api/login", {
		method: "POST", csrf: bootstrap.json.csrf_token,
		body: { credential_id: credentialID, password },
	});
	assert.equal(result.status, 200);
	const cookie = result.headers["set-cookie"]?.find(value => value.startsWith("__Host-pvd_session="))?.split(";", 1)[0];
	assert.ok(cookie, "fixture login must return a session cookie");
	assert.ok(result.json?.csrf_token, "fixture login must return CSRF synchronizer");
	return { cookie, csrf: result.json.csrf_token };
}

async function fixtureLogout(fixture, session) {
	const result = await fixtureRequest(fixture, "/api/logout", { ...session, method: "POST" });
	assert.equal(result.status, 204, "temporary fixture session should be explicitly closed");
}

async function qualifyShortSession(fixture, page, loginButton, context) {
	const boot = await fixtureRequest(fixture, "/api/csrf");
	assert.equal(boot.status, 200);
	assert.deepEqual(boot.json.session_limits, { absolute_seconds: 28800, inactivity_seconds: 1800 });
	for (const limits of [
		null, {},
		{ absolute_seconds: 28801, inactivity_seconds: 300 },
		{ absolute_seconds: 3600, inactivity_seconds: 1801 },
		{ absolute_seconds: 60, inactivity_seconds: 61 },
		{ absolute_seconds: 0, inactivity_seconds: 0 },
		{ absolute_seconds: 3600, inactivity_seconds: 300, shift_scope: "forged" },
	]) {
		const denied = await fixtureRequest(fixture, "/api/login", {
			method: "POST", csrf: boot.json.csrf_token,
			body: { credential_id: fixture.credential_id, password: fixture.password, session_limits: limits },
		});
		assert.equal(denied.status, 400, "malformed or extended limits rejected");
		assert.equal(denied.headers["set-cookie"], undefined, "invalid limits may not issue a cookie");
	}
	const independent = await fixtureLogin(fixture, fixture.read_only_credential_id, fixture.read_only_password);
	await page.getByText("Limitar la duración de esta sesión", { exact: true }).click();
	await page.getByLabel("Duración máxima").selectOption("3600");
	await page.getByLabel("Cerrar tras inactividad").selectOption("300");
	await page.locator(".session-limit-details").screenshot({ path: path.join(screenshotDirectory, "session-limits-desktop.png") });
	await page.setViewportSize({ width: 390, height: 844 });
	assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);
	await page.locator(".session-limit-details").screenshot({ path: path.join(screenshotDirectory, "session-limits-mobile.png") });
	await page.getByLabel("Contraseña").fill(fixture.password);
	const issued = page.waitForResponse(response => new URL(response.url()).pathname === "/api/login" && response.status() === 200);
	await loginButton.click();
	const issuedResponse = await issued;
	assert.match(await issuedResponse.headerValue("set-cookie"), /Max-Age=3600(?:;|$)/, "cookie cannot outlive chosen absolute deadline");
	await page.getByRole("heading", { name: "Agua de jamaica" }).waitFor();
	await page.locator("#new-product").fill("Borrador de sesión breve");
	fixtureProcess.stdin.write("advance-five-minutes\n");
	await page.getByText("La sesión terminó. Vuelve a iniciar sesión para consultar el catálogo.").waitFor({ timeout: 8000 });
	assert.equal(await page.locator(".product-row, #new-product").count(), 0);
	assert.equal(await page.evaluate(async () => (await fetch("/api/session", {cache:"no-store"})).status), 401);
	assert.equal((await fixtureRequest(fixture, "/api/session", independent)).status, 200, "default session unaffected by another user's shorter lifetime");
	await page.screenshot({ path: path.join(screenshotDirectory, "short-session-expired.png"), fullPage: true });
	assert.equal((await fixtureRequest(fixture, "/api/logout", { ...independent, method: "POST" })).status, 204);
	await page.setViewportSize({ width: 1440, height: 900 });
	await page.getByText("Limitar la duración de esta sesión", { exact: true }).click();
	assert.equal(await page.getByLabel("Duración máxima").inputValue(), "28800");
	assert.equal(await page.getByLabel("Cerrar tras inactividad").inputValue(), "1800");
	await page.getByText("Limitar la duración de esta sesión", { exact: true }).click();
	await page.getByLabel("Identificador de acceso").fill(fixture.credential_id);
	console.log("PASS: server maxima, malformed or extended limits denied, browser-selected shorter cookie and idle expiry, isolated default session preserved, defaults restored.");
}

async function qualifyOwnSessions(fixture, page) {
	const sameActor = await fixtureLogin(fixture, fixture.credential_id, fixture.password);
	const foreign = await fixtureLogin(fixture, fixture.read_only_credential_id, fixture.read_only_password);
	const panel = page.getByRole("region", { name: "Mis sesiones activas" });
	await page.getByRole("button", { name: "Mis sesiones", exact: true }).click();
	await panel.getByText("Esta sesión", { exact: true }).waitFor();
	assert.equal(await panel.locator(".session-card").count(), 2, "only own sessions displayed");
	assert.equal(await panel.getByRole("button", { name: "Revocar sesión 1" }).count(), 1);
	assert.equal(await panel.getByText("Actual", { exact: true }).count(), 1);
	await panel.screenshot({ path: path.join(screenshotDirectory, "own-sessions-desktop.png") });
	await page.setViewportSize({ width: 390, height: 844 });
	assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true, "mobile page must not overflow");
	await panel.screenshot({ path: path.join(screenshotDirectory, "own-sessions-mobile.png") });
	const revoke = panel.getByRole("button", { name: "Revocar sesión 1" });
	await revoke.click();
	const confirm = page.getByRole("dialog", { name: "¿Revocar esta sesión?" });
	await confirm.waitFor();
	assert.equal(await confirm.getByRole("button", { name: "Cancelar" }).evaluate(el => document.activeElement === el), true, "safe initial keyboard focus");
	await confirm.screenshot({ path: path.join(screenshotDirectory, "own-sessions-confirm.png") });
	await page.keyboard.press("Escape");
	await confirm.waitFor({ state: "hidden" });
	assert.equal(await revoke.evaluate(el => document.activeElement === el), true, "native dialog restores invoker focus");
	assert.equal((await fixtureRequest(fixture, "/api/session", sameActor)).status, 200);
	await revoke.click();
	await confirm.getByRole("button", { name: "Cancelar" }).click();
	await confirm.waitFor({ state: "hidden" });
	assert.equal((await fixtureRequest(fixture, "/api/session", sameActor)).status, 200);
	await revoke.click();
	await confirm.getByRole("button", { name: "Revocar sesión", exact: true }).click();
	await panel.getByText("La solicitud se completó. Revisa las sesiones activas.").waitFor();
	assert.equal(await panel.locator(".session-card").count(), 1);
	assert.equal((await fixtureRequest(fixture, "/api/session", sameActor)).status, 401);
	assert.equal((await fixtureRequest(fixture, "/api/session", foreign)).status, 200);
	assert.equal(await panel.getByText("Esta sesión", { exact: true }).count(), 1);
	await panel.screenshot({ path: path.join(screenshotDirectory, "own-sessions-revoked.png") });
	await page.getByRole("button", { name: "Ocultar mis sesiones" }).click();
	assert.equal(await page.locator(".session-card").count(), 0, "closed panel clears session data");
	await page.setViewportSize({ width: 1440, height: 900 });
	assert.equal((await fixtureRequest(fixture, "/api/logout", { ...foreign, method: "POST" })).status, 204);
	console.log("PASS: Firefox own-session inventory, mobile fit, safe confirm focus, Escape and cancel no-op, selected revoke, other actor preserved.");
}

async function qualifySelectiveShiftEnd(fixture, page, loginButton) {
	const bootstrap = await fixtureRequest(fixture, "/api/csrf");
	const forged = await fixtureRequest(fixture, "/api/login", {
		method: "POST", csrf: bootstrap.json.csrf_token,
		body: { credential_id: fixture.credential_id, password: fixture.password, shift_scope: "fixture-shift-b" },
	});
	assert.equal(forged.status, 400, "login must not accept a client-selected shift scope");
	const sameShift = await fixtureLogin(fixture, fixture.credential_id, fixture.password);
	const otherShift = await fixtureLogin(fixture, fixture.read_only_credential_id, fixture.read_only_password);
	assert.ok(sameShift.cookie !== otherShift.cookie, "independent sessions must have distinct opaque tokens");
	assert.equal((await fixtureRequest(fixture, "/api/session", sameShift)).status, 200);
	const before = await fixtureRequest(fixture, "/api/catalog", otherShift);
	assert.equal(before.status, 200);
	assert.deepEqual(before.json.permissions, ["catalog.read"]);
	await page.locator("#new-product").fill("Borrador de jornada");
	await page.getByRole("button", { name: "Mis sesiones", exact: true }).click();
	await page.getByRole("button", { name: "Revocar sesión 1" }).click();
	await page.getByRole("dialog", { name: "¿Revocar esta sesión?" }).waitFor();
	fixtureProcess.stdin.write("end-shift-a\n");
	await page.getByText("La sesión terminó. Vuelve a iniciar sesión para consultar el catálogo.").waitFor({ timeout: 8000 });
	assert.equal(await page.locator(".product-row, #new-product, .session-card, dialog[open]").count(), 0, "shift invalidation clears inventory and open confirmation");
	assert.equal((await fixtureRequest(fixture, "/api/session", sameShift)).status, 401);
	assert.equal((await fixtureRequest(fixture, "/api/catalog", sameShift)).status, 401);
	const denied = await fixtureRequest(fixture, "/api/catalog/mutations", {
		...sameShift, method: "POST", body: { operation: "category.create", idempotency_key: "ended-fixture-shift", name: "No debe crearse" },
	});
	assert.equal(denied.status, 401, "revoked same-shift token with former CSRF must not mutate");
	assert.equal((await fixtureRequest(fixture, "/api/session", otherShift)).status, 200);
	const after = await fixtureRequest(fixture, "/api/catalog", otherShift);
	assert.equal(after.status, 200);
	assert.deepEqual(after.json, before.json, "other shift keeps read access and no mutation leaks from revoked shift");
	await page.screenshot({ path: path.join(screenshotDirectory, "shift-ended.png"), fullPage: true });
	assert.equal((await fixtureRequest(fixture, "/api/logout", { ...otherShift, method: "POST" })).status, 204);
	// The fixture deliberately has fixed scopes, not real shift admission rules.
	// A new login is only used to continue the remaining independent E2E cases.
	await page.getByLabel("Identificador de acceso").fill(fixture.credential_id);
	await page.getByLabel("Contraseña").fill(fixture.password);
	await loginButton.click();
	await page.getByRole("heading", { name: "Agua de jamaica" }).waitFor({ state: "visible" });
	assert.equal(await page.locator("#new-product").inputValue(), "");
	console.log("PASS: two sessions in ended shift rejected, former CSRF mutation denied, other shift preserved, open Firefox cleared draft, session inventory and confirmation.");
}

async function qualifyStaleEdits(fixture, page) {
	await page.getByRole("button", { name: "Todos los productos" }).click();
	const concurrent = await fixtureLogin(fixture, fixture.credential_id, fixture.password);
	let catalog = await fixtureRequest(fixture, "/api/catalog", concurrent);
	const water = catalog.json.products.find(item => item.name === "Agua de jamaica");
	assert.ok(water);
	const row = page.locator(`.product-row[data-product-id="${water.id}"]`);
	await row.getByRole("button", { name: "Editar nombre/categoría" }).click();
	await row.getByLabel("Nombre del producto").fill("Borrador antiguo operador A");
	const updated = await fixtureRequest(fixture, "/api/catalog/mutations", {
		...concurrent, method: "POST", body: { operation: "product.update", id: water.id, idempotency_key: crypto.randomUUID(), expected_version: water.version, name: "Confirmado operador B", category_id: water.category_id },
	});
	assert.equal(updated.status, 200);
	await page.getByRole("button", { name: "Actualizar catálogo" }).click();
	await row.getByRole("alert").filter({ hasText: "El producto cambió" }).waitFor();
	assert.equal(await row.getByLabel("Nombre del producto").inputValue(), "Borrador antiguo operador A");
	let pending = page.waitForResponse(r => r.url().endsWith("/api/catalog/mutations") && r.request().method() === "POST");
	await row.getByRole("button", { name: "Guardar cambios" }).click();
	assert.equal((await pending).status(), 409);
	catalog = await fixtureRequest(fixture, "/api/catalog", concurrent);
	const saved = catalog.json.products.find(item => item.id === water.id);
	assert.equal(saved.name, "Confirmado operador B");
	assert.equal(saved.price, water.price);
	await row.getByRole("button", { name: "Empezar con la versión actual" }).click();
	await row.getByRole("button", { name: "Cancelar", exact: true }).click();
	await row.screenshot({ path: path.join(screenshotDirectory, "stale-product-conflict.png") });

	const category = catalog.json.categories.find(item => item.name === "Bebidas");
	assert.ok(category);
	const categoryRow = page.locator(".category-item", { has: page.locator(`[data-category-id="${category.id}"]`) });
	await categoryRow.getByRole("button", { name: "Renombrar" }).click();
	await categoryRow.getByLabel("Nuevo nombre de categoría").fill("Borrador categoría operador A");
	const categoryUpdated = await fixtureRequest(fixture, "/api/catalog/mutations", {
		...concurrent, method: "POST", body: { operation: "category.update", id: category.id, idempotency_key: crypto.randomUUID(), expected_version: category.version, name: "Categoría confirmada operador B" },
	});
	assert.equal(categoryUpdated.status, 200);
	await page.getByRole("button", { name: "Actualizar catálogo" }).click();
	const refreshed = page.locator(".category-item", { has: page.locator(`[data-category-id="${category.id}"]`) });
	await refreshed.getByRole("alert").filter({ hasText: "La categoría cambió" }).waitFor();
	assert.equal(await refreshed.getByLabel("Nuevo nombre de categoría").inputValue(), "Borrador categoría operador A");
	pending = page.waitForResponse(r => r.url().endsWith("/api/catalog/mutations") && r.request().method() === "POST");
	await refreshed.getByRole("button", { name: "Guardar nombre" }).click();
	assert.equal((await pending).status(), 409);
	catalog = await fixtureRequest(fixture, "/api/catalog", concurrent);
	assert.equal(catalog.json.categories.find(item => item.id === category.id).name, "Categoría confirmada operador B");
	await refreshed.getByRole("button", { name: "Empezar con la versión actual" }).click();
	await refreshed.getByRole("button", { name: "Cancelar", exact: true }).click();
	await refreshed.screenshot({ path: path.join(screenshotDirectory, "stale-category-conflict.png") });

	// Restore the shared fixture records so the following catalog qualification
	// starts from its documented seed values. This is an authenticated test
	// mutation and retains exact price while advancing the optimistic versions.
	catalog = await fixtureRequest(fixture, "/api/catalog", concurrent);
	const currentWater = catalog.json.products.find(item => item.id === water.id);
	const restoredProduct = await fixtureRequest(fixture, "/api/catalog/mutations", {
		...concurrent, method: "POST", body: { operation: "product.update", id: water.id,
			idempotency_key: crypto.randomUUID(), expected_version: currentWater.version,
			name: water.name, category_id: water.category_id },
	});
	assert.equal(restoredProduct.status, 200, "restore the synthetic product seed after conflict qualification");
	const currentCategory = catalog.json.categories.find(item => item.id === category.id);
	const restoredCategory = await fixtureRequest(fixture, "/api/catalog/mutations", {
		...concurrent, method: "POST", body: { operation: "category.update", id: category.id,
			idempotency_key: crypto.randomUUID(), expected_version: currentCategory.version, name: category.name },
	});
	assert.equal(restoredCategory.status, 200, "restore the synthetic category seed after conflict qualification");
	await page.getByRole("button", { name: "Actualizar catálogo" }).click();
	await page.getByRole("heading", { name: water.name, exact: true }).waitFor({ state: "visible" });
	assert.equal((await fixtureRequest(fixture, "/api/logout", { ...concurrent, method: "POST" })).status, 204);
	console.log("PASS: stale product and category edits return 409, preserve drafts and confirmed exact price.");
}

async function qualifyOrdersWorkspace(fixture, page, loginButton) {
	await page.getByRole("button", { name: "Cuentas y mesas" }).click();
	const workspace = page.getByRole("region", { name: "Cuentas y mesas" });
	await workspace.waitFor();
	await workspace.getByLabel("Nombre de mesa").fill("Mesa Firefox");
	await workspace.getByRole("button", { name: "Crear mesa" }).click();
	await workspace.getByText(/Mesa Firefox · active · 0 cuentas/).waitFor();
	const table = await page.evaluate(async () => { const response = await fetch("/api/orders", { credentials: "same-origin", cache: "no-store" }); return { status: response.status, json: await response.json() }; });
	assert.equal(table.status, 200);
	assert.ok(table.json.tables.some(item => item.name === "Mesa Firefox"));
	await workspace.screenshot({ path: path.join(screenshotDirectory, "orders-tables-desktop.png") });
	await page.setViewportSize({ width: 390, height: 844 });
	assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true, "orders workspace should fit mobile width");
	await workspace.screenshot({ path: path.join(screenshotDirectory, "orders-tables-mobile.png") });
	await page.setViewportSize({ width: 1440, height: 900 });

 // Two tabs share the same authenticated origin and durable intent store.
 const peer = await page.context().newPage();
 await peer.goto(fixture.url, {waitUntil:"networkidle"});
 await peer.getByRole("button", {name:"Cuentas y mesas"}).click();
 const peerWorkspace = peer.getByRole("region", {name:"Cuentas y mesas"});
 await peerWorkspace.getByRole("button", {name:"Abrir cuenta"}).waitFor();
 // Use the real request's exact body, cookie and CSRF via the trusted test CA.
 // Playwright's Node request context does not use the Firefox NSS trust DB.
 let lostResponse = false;
 let commitKey;
 await page.route("**/api/orders/mutations", async route => {
  if (lostResponse) return route.continue();
  const request=route.request();
  const headers=await request.allHeaders();
  const body=request.postDataJSON();
  const response=await fixtureRequest(fixture,"/api/orders/mutations",{method:"POST",cookie:headers.cookie,csrf:headers["x-csrf-token"],body});
  assert.equal(response.status,200,"open account commits before response is dropped");
  commitKey=body.idempotency_key;
  lostResponse=true;
  await route.abort("failed");
 });
 await workspace.getByRole("button", { name: "Abrir cuenta" }).click();
 await workspace.getByRole("alert").filter({hasText:"La intención quedó guardada"}).waitFor();
 await page.unroute("**/api/orders/mutations");
 assert.equal(lostResponse,true);

	const durablePending = await page.evaluate(async () => {
		const database = await new Promise((resolve, reject) => { const request = indexedDB.open("punto-de-venta-synthetic-pending-v1", 1); request.onsuccess = () => resolve(request.result); request.onerror = () => reject(request.error); });
		return await new Promise((resolve, reject) => { const request = database.transaction("commands", "readonly").objectStore("commands").get("order"); request.onsuccess = () => { resolve(request.result); database.close(); }; request.onerror = () => reject(request.error); });
	});
	assert.ok(durablePending?.body?.idempotency_key, "pending intent and key must be durably stored");
	assert.equal(JSON.stringify(durablePending).includes(fixture.password), false);
	assert.equal(JSON.stringify(durablePending).includes("csrf_token"), false, "CSRF is never persisted with pending intent");
	const foreign = await fixtureLogin(fixture, fixture.read_only_credential_id, fixture.read_only_password);
	assert.equal((await fixtureRequest(fixture, "/api/orders", foreign)).status, 403, "read-only identity cannot query orders");
	const foreignRecovery = await fixtureRequest(fixture, "/api/orders/reconcile", { ...foreign, method: "POST", body: durablePending.body });
	assert.equal(foreignRecovery.status, 403, "a different actor cannot discover or recover the pending result");
	const foreignWrite = await fixtureRequest(fixture, "/api/orders/mutations", { ...foreign, method: "POST", body: durablePending.body });
	assert.equal(foreignWrite.status, 403, "a read-only actor cannot create an account with valid CSRF");
	assert.equal((await fixtureRequest(fixture, "/api/logout", { ...foreign, method: "POST" })).status, 204);
 assert.equal(durablePending.body.idempotency_key,commitKey);
 let peerMutationRequests=0;
 await peer.route("**/api/orders/mutations",async route=>{peerMutationRequests++;await route.continue()});
 // An unrelated click in an already-open second tab must not replace the intent.
 await peerWorkspace.getByRole("button",{name:"Abrir cuenta"}).click();
 await peerWorkspace.getByRole("button",{name:"Recuperar o reintentar"}).waitFor();
 assert.equal(peerMutationRequests,0);
 await peerWorkspace.getByRole("button",{name:"Recuperar o reintentar"}).click();
 await peerWorkspace.getByText("Se recuperó el resultado confirmado.").waitFor();
 assert.equal(peerMutationRequests,0,"confirmed recovery must not POST another mutation");
 const recovered=await peer.evaluate(async()=>fetch("/api/orders",{cache:"no-store"}).then(r=>r.json()));
 assert.equal(recovered.accounts.length,1);
 await peerWorkspace.screenshot({path:path.join(screenshotDirectory,"orders-two-tab-committed-recovered.png")});
 console.log("PASS: committed response lost, peer recovered same intent using only reconcile, no mutation request, accounts=1");
  // Distinguish an unsent mutation from a committed response lost.
 await peer.unroute("**/api/orders/mutations");
 let unsent = false;
 await peer.route("**/api/orders/mutations",async route=>{
  assert.equal(route.request().postDataJSON().operation,"table.create");
  unsent=true;
  await route.abort("failed");
 });
 await peerWorkspace.getByLabel("Nombre de mesa").fill("Mesa sin envío");
 await peerWorkspace.getByRole("button",{name:"Crear mesa"}).click();
 await peerWorkspace.getByRole("alert").filter({hasText:"La intención quedó guardada"}).waitFor();
 assert.equal(unsent,true);
 await peer.unroute("**/api/orders/mutations");
 let originalRetries=0;
 await page.route("**/api/orders/mutations",async route=>{originalRetries++; await route.continue();});
 await workspace.getByRole("button",{name:"Actualizar",exact:true}).click();
 await workspace.getByRole("button",{name:"Recuperar o reintentar"}).waitFor();
 const beforeRetry=await peer.evaluate(async()=>fetch("/api/orders",{cache:"no-store"}).then(r=>r.json()));
 assert.equal(beforeRetry.tables.filter(t=>t.name==="Mesa sin envío").length,0);
 assert.equal(originalRetries,0,"passive refresh must not dispatch an uncommitted intent");
 await workspace.getByRole("button",{name:"Recuperar o reintentar"}).click();
 await workspace.getByText(/Mesa sin envío · active · 0 cuentas/).waitFor();
 assert.equal(originalRetries,1);
 const afterRetry=await peer.evaluate(async()=>fetch("/api/orders",{cache:"no-store"}).then(r=>r.json()));
 assert.equal(afterRetry.tables.filter(t=>t.name==="Mesa sin envío").length,1);
 await page.unroute("**/api/orders/mutations");
 console.log("PASS: unsent intent remained pending on passive refresh; explicit retry sent once and created exactly one table");
 await workspace.screenshot({path:path.join(screenshotDirectory,"orders-two-tab-unsent-retried.png")});
 await peer.close();

	await page.getByRole("button", { name: "Cerrar sesión" }).click();
	await page.getByRole("heading", { name: "Iniciar sesión" }).waitFor();
	await page.reload({ waitUntil: "networkidle" });
	await page.getByLabel("Identificador de acceso").fill(fixture.credential_id);
	await page.getByLabel("Contraseña").fill(fixture.password);
	await loginButton.click();
	await page.getByRole("heading", { name: "Catálogo" }).waitFor();
	await page.getByRole("button", { name: "Cuentas y mesas" }).click();
	await workspace.getByLabel("Cuenta seleccionada").waitFor();
	const afterRecovery = await page.evaluate(async () => fetch("/api/orders", { credentials: "same-origin", cache: "no-store" }).then(response => response.json()));
	assert.equal(afterRecovery.accounts.length, 1, "reconciliation must recover one committed account, not repeat the mutation");
	const accountRow = afterRecovery.accounts[0];
	await workspace.getByLabel("Modalidad").selectOption("takeaway");
	await workspace.getByText(/Modalidad:\s*Para llevar/).waitFor();
	await workspace.getByLabel("Mesa", {exact:true}).selectOption(afterRecovery.tables.find(item=>item.name==="Mesa Firefox").id);
 await workspace.getByText(/Mesa Firefox · active · 1 cuentas/).waitFor();
	const waterOption=workspace.getByLabel("Producto",{exact:true}).locator("option").filter({hasText:"Agua de jamaica"}); await workspace.getByLabel("Producto",{exact:true}).selectOption(await waterOption.getAttribute("value"));
	await workspace.getByLabel("Cantidad").fill("2");
	await workspace.getByRole("button", { name: "Añadir línea" }).click();
	await workspace.getByText(/2 × Agua de jamaica/).waitFor();
	await workspace.getByText(/2 × Agua de jamaica · MXN 95\.00/).waitFor();
	page.once("dialog", dialog => dialog.accept("3"));
	await workspace.getByRole("button", { name: "Editar cantidad" }).click();
	await workspace.getByText(/3 × Agua de jamaica · MXN 142\.50/).waitFor();
	const recoveredAfterEditsSession = await fixtureLogin(fixture, fixture.credential_id, fixture.password);
	const recoveredAfterEdits = await fixtureRequest(fixture, "/api/orders", recoveredAfterEditsSession);
	assert.equal(recoveredAfterEdits.json.accounts[0].account.modality, "takeaway");
	assert.equal(recoveredAfterEdits.json.accounts[0].account.table_id, accountRow.account.table_id ?? recoveredAfterEdits.json.tables.find(item => item.name === "Mesa Firefox").id);
	assert.equal(recoveredAfterEdits.json.accounts[0].draft_lines[0].line_total_minor, "14250");
	await fixtureLogout(fixture, recoveredAfterEditsSession);
	await page.screenshot({ path: path.join(screenshotDirectory, "orders-account-reconciled.png"), fullPage: true });
	// Transfers remain draft-only and unassigned-table. The split is committed,
	// but its response is deliberately lost; another open Firefox tab reconciles
	// the exact same key and does not POST a second mutation.
	await workspace.getByLabel("Mesa", { exact: true }).selectOption("");
	const transferLine = workspace.getByRole("checkbox", { name: /Dividir Agua de jamaica · 3/ });
	await transferLine.check();
	let splitResponseLost = false;
	let splitIntent;
	let splitCommitted;
	await page.route("**/api/orders/mutations", async route => {
		const body = route.request().postDataJSON();
		if (body.operation !== "account.draft.split") return route.continue();
		splitIntent = body;
		const headers = await route.request().allHeaders();
		splitCommitted = await fixtureRequest(fixture, "/api/orders/mutations", { method: "POST", cookie: headers.cookie, csrf: headers["x-csrf-token"], body });
		assert.equal(splitCommitted.status, 200);
		splitResponseLost = true;
		await route.abort("failed");
	});
	await workspace.getByRole("button", { name: "Dividir líneas seleccionadas" }).click();
	await workspace.getByRole("alert").filter({ hasText: "La intención quedó guardada" }).waitFor();
	await page.unroute("**/api/orders/mutations");
	assert.equal(splitResponseLost, true);
	assert.equal(splitIntent.operation, "account.draft.split");
	const splitDestinationID = splitCommitted.json.related_accounts[0].id;
	assert.equal(splitCommitted.json.moved_lines[0].account_id, splitDestinationID);
	const transferPeer = await page.context().newPage();
	let transferPeerMutationPosts = 0;
	await transferPeer.route("**/api/orders/mutations", async route => { transferPeerMutationPosts++; await route.continue(); });
	await transferPeer.goto(fixture.url, { waitUntil: "networkidle" });
	await transferPeer.getByRole("button", { name: "Cuentas y mesas" }).click();
	const transferPeerWorkspace = transferPeer.getByRole("region", { name: "Cuentas y mesas" });
	await transferPeerWorkspace.getByText("Se recuperó el resultado confirmado.").waitFor();
	assert.equal(transferPeerMutationPosts, 0, "confirmed split recovery must be read-only");
	const splitState = await transferPeer.evaluate(async () => fetch("/api/orders", { cache: "no-store" }).then(response => response.json()));
	const splitSource = splitState.accounts.find(item => item.account.id === splitIntent.account_id);
	const splitDestination = splitState.accounts.find(item => item.account.id === splitDestinationID);
	assert.equal(splitSource.draft_lines.length, 0);
	assert.equal(splitDestination.draft_lines.length, 1);
	assert.equal(splitDestination.draft_lines[0].account_id, splitDestinationID);
	assert.equal(splitDestination.total_minor, "14250");
	await transferPeerWorkspace.screenshot({ path: path.join(screenshotDirectory, "orders-transfer-split-recovered.png"), fullPage: true });
	// Refresh the original tab's IndexedDB view, then join the destination back
	// using the exact current versions. The snapshots must remain on the line.
	await workspace.getByRole("button", { name: "Actualizar", exact: true }).click();
	await workspace.getByLabel("Cuenta seleccionada").selectOption(splitDestinationID);
	await workspace.getByLabel("Integrar esta cuenta en").selectOption(splitIntent.account_id);
	await workspace.getByRole("button", { name: "Integrar cuenta" }).click();
	await page.getByText("Cambio guardado.", { exact: true }).waitFor();
	await workspace.getByText(/3 × Agua de jamaica · MXN 142\.50/).waitFor();
	const joinedState = await page.evaluate(async () => fetch("/api/orders", { cache: "no-store" }).then(response => response.json()));
	assert.equal(joinedState.accounts.length, 1);
	assert.equal(joinedState.accounts[0].account.id, splitIntent.account_id);
	assert.equal(joinedState.accounts[0].total_minor, "14250");
	assert.equal(joinedState.accounts[0].draft_lines[0].applied_options.length, 0);
	// A transfer selection is scoped to the currently visible account revision.
	// Switching between two populated accounts must clear it before any request.
	await workspace.getByRole("button", { name: "Abrir cuenta" }).click();
	await workspace.getByLabel("Cuenta seleccionada").waitFor();
	await workspace.getByLabel("Modalidad").selectOption("takeaway");
	const newAccountState = await page.evaluate(async () => fetch("/api/orders", { cache: "no-store" }).then(response => response.json()));
	const newAccount = newAccountState.accounts.find(item => item.draft_lines.length === 0);
	assert.ok(newAccount, "a second synthetic account should be open");
	const productOption = workspace.getByLabel("Producto", { exact: true }).locator("option").filter({ hasText: "Agua de jamaica" });
	await workspace.getByLabel("Producto", { exact: true }).selectOption(await productOption.getAttribute("value"));
	await workspace.getByLabel("Cantidad").fill("1");
	await workspace.getByRole("button", { name: "Añadir línea" }).click();
	await workspace.getByRole("checkbox", { name: /Dividir Agua de jamaica · 1/ }).check();
	const populated = await page.evaluate(async () => fetch("/api/orders", { cache: "no-store" }).then(response => response.json()));
	const otherAccount = populated.accounts.find(item => item.account.id !== newAccount.account.id);
	assert.ok(otherAccount?.draft_lines.length > 0);
	await workspace.getByLabel("Cuenta seleccionada").selectOption(otherAccount.account.id);
	assert.equal(await workspace.getByRole("button", { name: "Dividir líneas seleccionadas" }).isDisabled(), true, "selection from another account may not enable split");
	assert.equal(await workspace.locator('input[type="checkbox"]').evaluateAll(items => items.every(item => !item.checked)), true, "no transfer line from another account remains selected");
	// Destination selection is a reviewed versioned intent too. Move the source
	// to the target's modality, select it, then advance the target twice while
	// keeping it compatible. Refreshing must invalidate the old consent.
	let joinSetup = await page.evaluate(async () => fetch("/api/orders", { cache: "no-store" }).then(response => response.json()));
	let joinSource = joinSetup.accounts.find(item => item.account.id === otherAccount.account.id).account;
	let joinDestination = joinSetup.accounts.find(item => item.account.id === newAccount.account.id).account;
	assert.ok(joinSource && joinDestination && joinSource.status === "open" && joinDestination.status === "open");
	assert.equal(joinSource.table_id ?? "", "", "the synthetic join source must not be table-assigned");
	assert.equal(joinDestination.table_id ?? "", "", "the synthetic join destination must not be table-assigned");
	const joinActorLogin = await fixtureLogin(fixture, fixture.credential_id, fixture.password);
	for (const account of [joinSource, joinDestination]) {
		if (account.modality !== "counter") {
			const aligned = await fixtureRequest(fixture, "/api/orders/mutations", { ...joinActorLogin, method: "POST", body: { operation: "account.modality.set", idempotency_key: `join-align-${account.id}`, account_id: account.id, expected_account_version: account.version, modality: "counter" } });
			assert.equal(aligned.status, 200, `align synthetic join account: ${JSON.stringify(aligned.json)}`);
		}
	}
	await fixtureLogout(fixture, joinActorLogin);
	joinSetup = await page.evaluate(async () => fetch("/api/orders", { cache: "no-store" }).then(response => response.json()));
	joinSource = joinSetup.accounts.find(item => item.account.id === otherAccount.account.id).account;
	joinDestination = joinSetup.accounts.find(item => item.account.id === newAccount.account.id).account;
	await workspace.getByRole("button", { name: "Actualizar", exact: true }).click();
	const reviewedModalityLabel = joinDestination.modality === "counter" ? "Mostrador" : joinDestination.modality === "takeaway" ? "Para llevar" : joinDestination.modality;
	await workspace.getByText(new RegExp(`Modalidad:\\s*${reviewedModalityLabel}`)).waitFor();
	await workspace.getByLabel("Integrar esta cuenta en").selectOption(newAccount.account.id);
	let joinTarget = joinDestination;
	const actorLogin = await fixtureLogin(fixture, fixture.credential_id, fixture.password);
	for (const modality of ["counter", "counter"]) {
		const changed = await fixtureRequest(fixture, "/api/orders/mutations", { ...actorLogin, method: "POST", body: { operation: "account.modality.set", idempotency_key: `join-target-revision-${joinTarget.version}`, account_id: joinTarget.id, expected_account_version: joinTarget.version, modality } });
		assert.equal(changed.status, 200, `compatible target version advance should succeed: ${JSON.stringify(changed.json)}`);
		joinTarget = changed.json.account;
	}
	await fixtureLogout(fixture, actorLogin);
	await workspace.getByRole("button", { name: "Actualizar", exact: true }).click();
	const staleJoinNotice = workspace.getByRole("status").filter({ hasText: "La selección anterior de destino quedó sin confirmar." });
	await staleJoinNotice.waitFor();
	assert.match(await staleJoinNotice.innerText(), /versión \d+ y total MXN/);
	assert.equal(await workspace.getByRole("button", { name: "Integrar cuenta" }).isDisabled(), true, "a destination selection from an older version must not authorize the latest version");
	let draftJoinPosts = 0;
	await page.route("**/api/orders/mutations", async route => {
		if (route.request().postDataJSON().operation === "account.draft.join") draftJoinPosts++;
		await route.continue();
	});
	await workspace.screenshot({ path: path.join(screenshotDirectory, "orders-stale-join-target-desktop.png"), fullPage: true });
	await page.setViewportSize({ width: 390, height: 844 });
	assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true, "stale join review must fit compact Firefox viewport");
	await workspace.screenshot({ path: path.join(screenshotDirectory, "orders-stale-join-target-compact.png"), fullPage: true });
	await page.setViewportSize({ width: 1440, height: 900 });
	assert.equal(draftJoinPosts, 0, "stale target cannot POST while review is required");
	await workspace.getByLabel("Integrar esta cuenta en").selectOption(newAccount.account.id);
	assert.equal(await workspace.getByRole("button", { name: "Integrar cuenta" }).isDisabled(), false, "explicitly reviewing the current target version should enable join");
	await workspace.getByRole("button", { name: "Integrar cuenta" }).click();
	await page.getByText("Cambio guardado.", { exact: true }).waitFor();
	assert.equal(draftJoinPosts, 1, "explicit re-review sends exactly one join request");
	await page.unroute("**/api/orders/mutations");
	const reviewedJoin = await page.evaluate(async () => fetch("/api/orders", { cache: "no-store" }).then(response => response.json()));
	assert.equal(reviewedJoin.accounts.find(item => item.account.id === joinSource.id), undefined, "joined source is no longer an open account");
	assert.equal(reviewedJoin.accounts.find(item => item.account.id === joinDestination.id).draft_lines.length, 2);
	await workspace.getByLabel("Cuenta seleccionada").selectOption(joinDestination.id);
	await workspace.getByLabel("Modalidad").selectOption("counter");
	await page.getByText("Cambio guardado.", { exact: true }).waitFor();
	await workspace.getByLabel("Mesa", { exact: true }).selectOption(table.json.tables.find(item => item.name === "Mesa Firefox").id);
	await page.getByText("Cambio guardado.", { exact: true }).waitFor();
	await workspace.getByText(/Mesa Firefox · active · 1 cuentas/).waitFor();
	assert.equal(await workspace.getByLabel("Integrar esta cuenta en").locator("option").count(), 1, "table-assigned source has no incompatible join destination");
	assert.equal(await workspace.getByRole("button", { name: "Integrar cuenta" }).isDisabled(), true);
	await workspace.screenshot({ path: path.join(screenshotDirectory, "orders-transfer-selection-scoped.png"), fullPage: true });
	console.log("PASS: Firefox transfer selection cleared across accounts; table-assigned source exposes no join destination.");
	const joinedCookies = await browserContext.cookies(fixture.url);
	const joinedSessionCookie = joinedCookies.find(cookie => cookie.name === "__Host-pvd_session");
	assert.ok(joinedSessionCookie, "the current Firefox session must be available for the joined-source rejection");
	const joinedCookie = `${joinedSessionCookie.name}=${joinedSessionCookie.value}`;
	const joinedSession = await fixtureRequest(fixture, "/api/session", { cookie: joinedCookie });
	assert.equal(joinedSession.status, 200, `current Firefox session must remain active: ${JSON.stringify(joinedSession.json)}`);
	const joinedWrite = await fixtureRequest(fixture, "/api/orders/mutations", { cookie: joinedCookie, csrf: joinedSession.json.csrf_token, method: "POST", body: { operation: "order.draft_line.update", idempotency_key: "firefox-joined-source-denied", account_id: splitDestinationID, expected_account_version: "1", line_id: splitCommitted.json.moved_lines[0].id, expected_line_version: "1", quantity: "2" } });
	assert.equal(joinedWrite.status, 409);
	assert.equal(joinedWrite.json.code, "account_joined");
	await workspace.screenshot({ path: path.join(screenshotDirectory, "orders-transfer-joined.png"), fullPage: true });
	// Run the independent quote regression while this same browser tab is clean
	// after split reconciliation and before a denied/revoked pending intent is
	// deliberately retained by the confirmed-line recovery test.
	await qualifyOrderQuote(fixture, page);
	// Seed two confirmed synthetic accounts and exercise the protected service
	// through the actual HTTPS workspace. First recover a committed response loss
	// in another tab; then revoke the specific permission while a second move is
	// pending and verify that recovery stays blocked without another mutation.
	fixtureProcess.stdin.write("seed-confirmed-line-move\n");
	let confirmedFixture;
	for (let attempt = 0; attempt < 50; attempt++) {
		confirmedFixture = await page.evaluate(async () => fetch("/api/orders", { cache: "no-store" }).then(response => response.json()));
		if (confirmedFixture.accounts.filter(item => item.confirmed && item.draft_lines.some(line => line.product_name === "Movimiento confirmado sintético")).length === 2) break;
		await page.waitForTimeout(100);
	}
	const confirmedAccounts = confirmedFixture.accounts.filter(item => item.confirmed && item.draft_lines.some(line => line.product_name === "Movimiento confirmado sintético"));
	assert.equal(confirmedAccounts.length, 2, "browser-only fixture must seed two confirmed accounts");
	const confirmedSource = confirmedAccounts[0];
	const confirmedDestination = confirmedAccounts[1];
	// The fixture grant was added after this browser session was issued. Re-login
	// so the UI receives the current permission snapshot before selecting lines.
	await page.getByRole("button", { name: "Cerrar sesión" }).click();
	await page.getByRole("heading", { name: "Iniciar sesión" }).waitFor();
	await page.getByLabel("Identificador de acceso").fill(fixture.credential_id);
	await page.getByLabel("Contraseña").fill(fixture.password);
	await loginButton.click();
	await page.getByRole("heading", { name: "Catálogo" }).waitFor();
	await page.getByRole("button", { name: "Cuentas y mesas" }).click();
	const confirmedSession = await page.evaluate(async () => fetch("/api/session", { cache: "no-store" }).then(response => response.json()));
	assert.ok(confirmedSession.permissions.includes("orders.confirmed_line.move"), `fresh session permissions missing move grant: ${JSON.stringify(confirmedSession.permissions)}`);
	await workspace.getByRole("button", { name: "Actualizar", exact: true }).click();
	await workspace.getByLabel("Cuenta seleccionada").selectOption(confirmedSource.account.id);
	const confirmedLineCheckbox = workspace.getByRole("checkbox", { name: /Mover línea confirmada Movimiento confirmado sintético/ });
	for (let attempt = 0; attempt < 50 && !(await confirmedLineCheckbox.isEnabled()); attempt++) await page.waitForTimeout(100);
	assert.equal(await confirmedLineCheckbox.isEnabled(), true, "confirmed-line control should unlock after exact account refresh, with no pending intent");
	assert.equal(await workspace.getByLabel("Modalidad").isDisabled(), true, "confirmed account modality must be read-only");
	assert.equal(await workspace.getByLabel("Mesa", { exact: true }).isDisabled(), true, "confirmed account table assignment must be read-only");
	assert.equal(await workspace.getByRole("button", { name: "Editar cantidad" }).first().isDisabled(), true, "confirmed line quantity must be read-only");
	await workspace.screenshot({ path: path.join(screenshotDirectory, "orders-confirmed-account-immutable-controls.png"), fullPage: true });
	await confirmedLineCheckbox.check();
	await workspace.getByLabel("Mover líneas confirmadas a").selectOption(confirmedDestination.account.id);
	let confirmedMoveBody;
	let confirmedMoveCommit;
	let confirmedMoveDropped = false;
	await page.route("**/api/orders/mutations", async route => {
		const body = route.request().postDataJSON();
		if (body.operation !== "account.confirmed_lines.move") return route.continue();
		confirmedMoveBody = body;
		const headers = await route.request().allHeaders();
		confirmedMoveCommit = await fixtureRequest(fixture, "/api/orders/mutations", { method: "POST", cookie: headers.cookie, csrf: headers["x-csrf-token"], body });
		if (confirmedMoveCommit.status !== 200) throw new Error(`confirmed-line move fixture request/response: ${JSON.stringify({ body, response: confirmedMoveCommit })}`);
		assert.equal(confirmedMoveCommit.status, 200, "confirmed-line move should commit before its response is dropped");
		confirmedMoveDropped = true;
		await route.abort("failed");
	});
	await workspace.getByRole("button", { name: "Mover líneas confirmadas" }).click();
	await workspace.getByRole("alert").filter({ hasText: "La intención quedó guardada" }).waitFor();
	await page.unroute("**/api/orders/mutations");
	assert.equal(confirmedMoveDropped, true);
	const confirmedPeer = await page.context().newPage();
	let confirmedPeerMutationPosts = 0;
	await confirmedPeer.route("**/api/orders/mutations", async route => { confirmedPeerMutationPosts++; await route.continue(); });
	await confirmedPeer.goto(fixture.url, { waitUntil: "networkidle" });
	await confirmedPeer.getByRole("button", { name: "Cuentas y mesas" }).click();
	const confirmedPeerWorkspace = confirmedPeer.getByRole("region", { name: "Cuentas y mesas" });
	await confirmedPeerWorkspace.getByText("Se recuperó el resultado confirmado.").waitFor();
	assert.equal(confirmedPeerMutationPosts, 0, "confirmed move recovery must not POST a second mutation");
	const movedConfirmedState = await confirmedPeer.evaluate(async () => fetch("/api/orders", { cache: "no-store" }).then(response => response.json()));
	assert.equal(movedConfirmedState.accounts.find(item => item.account.id === confirmedSource.account.id).draft_lines.length, 0);
	assert.equal(movedConfirmedState.accounts.find(item => item.account.id === confirmedDestination.account.id).draft_lines.length, 2);
	await confirmedPeerWorkspace.screenshot({ path: path.join(screenshotDirectory, "orders-confirmed-line-move-recovered.png"), fullPage: true });
	await confirmedPeer.close();
	console.log("PASS: confirmed-line move committed over trusted HTTPS; peer tab recovered exact pending key read-only, one line assignment changed.");

	// A second same-actor session advances only the selected destination while
	// the source selection stays current. The browser must require fresh target
	// review before it emits the confirmed-line move request.
	fixtureProcess.stdin.write("seed-confirmed-line-target-review\n");
	let targetReviewFixture;
	for (let attempt = 0; attempt < 50; attempt++) {
		targetReviewFixture = await page.evaluate(async () => fetch("/api/orders", { cache: "no-store" }).then(response => response.json()));
		if (targetReviewFixture.accounts.filter(item => item.confirmed && item.draft_lines.some(line => line.product_name === "Revisión destino sintética")).length === 3) break;
		await page.waitForTimeout(100);
	}
	const targetReviewAccounts = targetReviewFixture.accounts.filter(item => item.confirmed && item.draft_lines.some(line => line.product_name === "Revisión destino sintética"));
	assert.equal(targetReviewAccounts.length, 3, "three independent confirmed accounts are required for destination revision test");
	const reviewSource = targetReviewAccounts[0];
	const reviewDestination = targetReviewAccounts[1];
	const reviewPeerSource = targetReviewAccounts[2];
	await workspace.getByRole("button", { name: "Actualizar", exact: true }).click();
	await workspace.getByLabel("Cuenta seleccionada").selectOption(reviewSource.account.id);
	await workspace.getByRole("checkbox", { name: /Mover línea confirmada Revisión destino sintética/ }).check();
	await workspace.getByLabel("Mover líneas confirmadas a").selectOption(reviewDestination.account.id);
	const reviewSourceVersion = reviewSource.account.version;
	const destinationAdvanceSession = await fixtureLogin(fixture, fixture.credential_id, fixture.password);
	const destinationAdvance = await fixtureRequest(fixture, "/api/orders/mutations", { ...destinationAdvanceSession, method: "POST", body: {
		operation: "account.confirmed_lines.move", idempotency_key: "firefox-confirmed-destination-advance",
		account_id: reviewPeerSource.account.id, expected_account_version: reviewPeerSource.account.version,
		destination_account_id: reviewDestination.account.id, expected_destination_version: reviewDestination.account.version,
		lines: reviewPeerSource.draft_lines.map(line => ({ line_id: line.id, expected_line_version: line.version })),
	} });
	assert.equal(destinationAdvance.status, 200, `second session must advance destination version: ${JSON.stringify(destinationAdvance.json)}`);
	await fixtureLogout(fixture, destinationAdvanceSession);
	const afterDestinationAdvance = await page.evaluate(async () => fetch("/api/orders", { cache: "no-store" }).then(response => response.json()));
	assert.equal(afterDestinationAdvance.accounts.find(item => item.account.id === reviewSource.account.id).account.version, reviewSourceVersion, "the concurrent destination update must leave the source version unchanged");
	let confirmedTargetMovePosts = 0;
	await page.route("**/api/orders/mutations", async route => {
		if (route.request().postDataJSON().operation === "account.confirmed_lines.move") confirmedTargetMovePosts++;
		await route.continue();
	});
	await workspace.getByRole("button", { name: "Actualizar", exact: true }).click();
	const staleConfirmedNotice = workspace.getByRole("status").filter({ hasText: "La selección anterior de destino quedó sin confirmar." });
	await staleConfirmedNotice.waitFor();
	assert.match(await staleConfirmedNotice.innerText(), /versión \d+ y total MXN/);
	assert.equal(await workspace.getByRole("button", { name: "Mover líneas confirmadas" }).isDisabled(), true);
	await workspace.screenshot({ path: path.join(screenshotDirectory, "orders-stale-confirmed-target-desktop.png"), fullPage: true });
	await page.setViewportSize({ width: 390, height: 844 });
	assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true, "stale confirmed target review must fit compact Firefox viewport");
	await workspace.screenshot({ path: path.join(screenshotDirectory, "orders-stale-confirmed-target-compact.png"), fullPage: true });
	await page.setViewportSize({ width: 1440, height: 900 });
	assert.equal(confirmedTargetMovePosts, 0, "stale confirmed destination cannot POST before re-review");
	await workspace.getByLabel("Mover líneas confirmadas a").selectOption(reviewDestination.account.id);
	assert.equal(await workspace.getByRole("button", { name: "Mover líneas confirmadas" }).isDisabled(), false, "fresh explicit destination selection enables confirmed-line movement");
	await workspace.getByRole("button", { name: "Mover líneas confirmadas" }).click();
	await page.getByText("Cambio guardado.", { exact: true }).waitFor();
	assert.equal(confirmedTargetMovePosts, 1, "freshly reviewed confirmed destination emits exactly one POST");
	await page.unroute("**/api/orders/mutations");
	const reviewedConfirmedState = await page.evaluate(async () => fetch("/api/orders", { cache: "no-store" }).then(response => response.json()));
	assert.equal(Number(reviewedConfirmedState.accounts.find(item => item.account.id === reviewSource.account.id).account.version), Number(reviewSourceVersion) + 1, "only the accepted transfer advances the source after the concurrent target-only update");
	const reviewedConfirmedDestination = reviewedConfirmedState.accounts.find(item => item.account.id === reviewDestination.account.id);
	assert.equal(reviewedConfirmedDestination.draft_lines.length, 3, "both independently moved lines appear once at the destination");
	assert.equal(reviewedConfirmedDestination.total_minor, "750", "confirmed destination total remains exact after two moves");
	await workspace.screenshot({ path: path.join(screenshotDirectory, "orders-confirmed-target-reviewed-once.png"), fullPage: true });
	console.log("PASS: two same-actor sessions advanced only the destination; Firefox blocked both stale transfer POSTs until explicit review and sent one request per transfer.");

	// A destination can advance after selection but before submit. The stale
	// command must be rejected and kept byte-for-byte in IndexedDB; reload and
	// reconcile do not retry it. Only after the operator discards that definitive
	// conflict and explicitly reviews the current destination can a new key run.
	fixtureProcess.stdin.write("seed-confirmed-line-target-conflict\n");
	let conflictFixture;
	for (let attempt = 0; attempt < 50; attempt++) {
		conflictFixture = await page.evaluate(async () => fetch("/api/orders", { cache: "no-store" }).then(response => response.json()));
		if (conflictFixture.accounts.filter(item => item.confirmed && item.draft_lines.some(line => line.product_name === "Conflicto destino sintético")).length === 3) break;
		await page.waitForTimeout(100);
	}
	const conflictAccounts = conflictFixture.accounts.filter(item => item.confirmed && item.draft_lines.some(line => line.product_name === "Conflicto destino sintético"));
	assert.equal(conflictAccounts.length, 3);
	const conflictSource = conflictAccounts[0];
	const conflictDestination = conflictAccounts[1];
	const conflictPeerSource = conflictAccounts[2];
	assert.equal(Number(conflictDestination.account.version), 2, "operator A must review destination v2");
	await workspace.getByRole("button", { name: "Actualizar", exact: true }).click();
	await workspace.getByLabel("Cuenta seleccionada").selectOption(conflictSource.account.id);
	await workspace.getByRole("checkbox", { name: /Mover línea confirmada Conflicto destino sintético/ }).check();
	await workspace.getByLabel("Mover líneas confirmadas a").selectOption(conflictDestination.account.id);
	let conflictedBody;
	let reviewedAfterConflictBody;
	let conflictPosts = 0;
	let injectedPeerAdvance = false;
	await page.route("**/api/orders/mutations", async route => {
		const body = route.request().postDataJSON();
		if (body.operation !== "account.confirmed_lines.move") return route.continue();
		conflictPosts++;
		if (conflictPosts === 1) conflictedBody = body;
		else reviewedAfterConflictBody = body;
		if (!injectedPeerAdvance) {
			injectedPeerAdvance = true;
			const peerSession = await fixtureLogin(fixture, fixture.credential_id, fixture.password);
			const peer = await fixtureRequest(fixture, "/api/orders/mutations", { ...peerSession, method: "POST", body: {
				operation: "account.confirmed_lines.move", idempotency_key: "firefox-conflict-peer-advance",
				account_id: conflictPeerSource.account.id, expected_account_version: conflictPeerSource.account.version,
				destination_account_id: conflictDestination.account.id, expected_destination_version: conflictDestination.account.version,
				lines: conflictPeerSource.draft_lines.map(line => ({ line_id: line.id, expected_line_version: line.version })),
			} });
			assert.equal(peer.status, 200, "peer destination revision must commit before the stale request reaches the server");
			assert.equal(Number(peer.json.account_version), Number(conflictDestination.account.version) + 1, "the peer advances destination v2 to v3");
			await fixtureLogout(fixture, peerSession);
		}
		await route.continue();
	});
	const staleResponse = page.waitForResponse(response => response.url().includes("/api/orders/mutations") && response.request().method() === "POST" && response.request().postDataJSON().operation === "account.confirmed_lines.move");
	await workspace.getByRole("button", { name: "Mover líneas confirmadas" }).click();
	assert.equal((await staleResponse).status(), 409, "the stale destination version must be rejected");
	await workspace.getByRole("status").filter({ hasText: "El servidor rechazó la versión." }).waitFor();
	assert.equal(conflictPosts, 1, "the rejected command was sent once");
	const savedConflict = await page.evaluate(() => new Promise((resolve, reject) => {
		const request = indexedDB.open("punto-de-venta-synthetic-pending-v1", 1);
		request.onerror = () => reject(request.error);
		request.onsuccess = () => {
			const db = request.result;
			const tx = db.transaction("commands", "readonly");
			const get = tx.objectStore("commands").get("order");
			get.onsuccess = () => resolve(get.result);
			get.onerror = () => reject(get.error);
			tx.oncomplete = () => db.close();
		};
	}));
	assert.equal(savedConflict.disposition, "version_conflict");
	assert.deepEqual(savedConflict.body, conflictedBody, "the durable original intent must retain the exact stale destination version and idempotency key");
	assert.equal(savedConflict.body.expected_destination_version, conflictDestination.account.version);
	const rejectedDomainState = await page.evaluate(async () => fetch("/api/orders", { cache: "no-store" }).then(response => response.json()));
	assert.equal(rejectedDomainState.accounts.find(item => item.account.id === conflictSource.account.id).draft_lines.length, 1, "409 must have no source effect");
	assert.equal(rejectedDomainState.accounts.find(item => item.account.id === conflictDestination.account.id).draft_lines.length, 2, "409 must not duplicate the target line");
	await workspace.screenshot({ path: path.join(screenshotDirectory, "orders-destination-409-intent-retained.png"), fullPage: true });
	await page.reload({ waitUntil: "networkidle" });
	await page.getByRole("button", { name: "Cuentas y mesas" }).click();
	const conflictWorkspace = page.getByRole("region", { name: "Cuentas y mesas" });
	await conflictWorkspace.getByText("El servidor rechazó la versión. Se conserva la intención original sin rebasarla ni reenviarla.").waitFor();
	await conflictWorkspace.getByRole("button", { name: "Actualizar", exact: true }).click();
	await page.waitForTimeout(150);
	assert.equal(conflictPosts, 1, "reload and ordinary reconciliation do not retry a definitive conflict");
	const retainedAfterReload = await page.evaluate(() => new Promise((resolve, reject) => {
		const request = indexedDB.open("punto-de-venta-synthetic-pending-v1", 1);
		request.onerror = () => reject(request.error);
		request.onsuccess = () => { const db = request.result; const tx = db.transaction("commands", "readonly"); const get = tx.objectStore("commands").get("order"); get.onsuccess = () => resolve(get.result); tx.oncomplete = () => db.close(); };
	}));
	assert.deepEqual(retainedAfterReload.body, conflictedBody);
	assert.equal(retainedAfterReload.disposition, "version_conflict");
	await conflictWorkspace.getByRole("button", { name: "Retirar intento rechazado" }).click();
	await conflictWorkspace.getByText("La intención rechazada se retiró. Actualiza la cuenta y prepara una operación nueva.").waitFor();
	assert.equal(conflictPosts, 1, "retiring a definitive rejected intent has no mutation effect");
	await conflictWorkspace.getByRole("button", { name: "Actualizar", exact: true }).click();
	await conflictWorkspace.getByLabel("Cuenta seleccionada").selectOption(conflictSource.account.id);
	await conflictWorkspace.getByRole("checkbox", { name: /Mover línea confirmada Conflicto destino sintético/ }).check();
	await conflictWorkspace.getByLabel("Mover líneas confirmadas a").selectOption(conflictDestination.account.id);
	const revisedMove = conflictWorkspace.getByRole("button", { name: "Mover líneas confirmadas" });
	assert.equal(await revisedMove.isEnabled(), true, "a new action becomes available only after rejected-intent resolution and explicit target review");
	await revisedMove.click();
	await conflictWorkspace.getByText("Cambio guardado.", { exact: true }).waitFor();
	assert.equal(conflictPosts, 2, "the reviewed new intent sends exactly once");
	assert.notEqual(reviewedAfterConflictBody.idempotency_key, conflictedBody.idempotency_key, "the reviewed new intent uses a distinct idempotency key");
	const finalConflictState = await page.evaluate(async () => fetch("/api/orders", { cache: "no-store" }).then(response => response.json()));
	assert.equal(finalConflictState.accounts.find(item => item.account.id === conflictSource.account.id).draft_lines.length, 0, "the rejected request had no source effect; only the explicitly reviewed new intent moved the line");
	const finalConflictDestination = finalConflictState.accounts.find(item => item.account.id === conflictDestination.account.id);
	assert.equal(finalConflictDestination.draft_lines.length, 3);
	assert.equal(finalConflictDestination.total_minor, "750");
	await conflictWorkspace.screenshot({ path: path.join(screenshotDirectory, "orders-destination-conflict-resolved-after-review.png"), fullPage: true });
	await page.unroute("**/api/orders/mutations");
	console.log("PASS: stale destination returned 409; exact pending intent survived reload with no auto-retry, then a distinct reviewed key committed once after explicit resolution.");

	await workspace.getByRole("button", { name: "Actualizar", exact: true }).click();
	const reverseSource = confirmedDestination.account.id;
	const reverseDestination = confirmedSource.account.id;
	await workspace.getByLabel("Cuenta seleccionada").selectOption(reverseSource);
	await workspace.getByRole("checkbox", { name: /Mover línea confirmada Movimiento confirmado sintético/ }).first().check();
	await workspace.getByLabel("Mover líneas confirmadas a").selectOption(reverseDestination);
	let revokedMoveBody;
	let revokedMoveCommit;
	let revokedMoveHeaders;
	await page.route("**/api/orders/mutations", async route => {
		const body = route.request().postDataJSON();
		if (body.operation !== "account.confirmed_lines.move") return route.continue();
		revokedMoveBody = body;
		const headers = await route.request().allHeaders();
		revokedMoveHeaders = headers;
		revokedMoveCommit = await fixtureRequest(fixture, "/api/orders/mutations", { method: "POST", cookie: headers.cookie, csrf: headers["x-csrf-token"], body });
		if (revokedMoveCommit.status !== 200) throw new Error(`reverse confirmed-line move fixture request/response: ${JSON.stringify({ body, response: revokedMoveCommit })}`);
		assert.equal(revokedMoveCommit.status, 200, "reverse confirmed-line move should commit before its response is dropped");
		await route.abort("failed");
	});
	await workspace.getByRole("button", { name: "Mover líneas confirmadas" }).click();
	await workspace.getByRole("alert").filter({ hasText: "La intención quedó guardada" }).waitFor();
	await page.unroute("**/api/orders/mutations");
	fixtureProcess.stdin.write("orders.confirmed_line.move\n");
	let revokedSession;
	for (let attempt = 0; attempt < 50; attempt++) {
		revokedSession = await fixtureRequest(fixture, "/api/session", { cookie: revokedMoveHeaders.cookie, csrf: revokedMoveHeaders["x-csrf-token"] });
		if (revokedSession.status === 200 && !revokedSession.json.permissions.includes("orders.confirmed_line.move")) break;
		await page.waitForTimeout(100);
	}
	assert.equal(revokedSession?.status, 200, "existing session should remain readable after a grant is removed");
	assert.equal(revokedSession.json.permissions.includes("orders.confirmed_line.move"), false, "existing session must observe removal of the specific move permission");
	const revokedReplay = await fixtureRequest(fixture, "/api/orders/mutations", { method: "POST", cookie: revokedMoveHeaders.cookie, csrf: revokedMoveHeaders["x-csrf-token"], body: revokedMoveBody });
	assert.equal(revokedReplay.status, 403, "current permission must be checked before replaying the committed move");
	const revokedPeer = await page.context().newPage();
	let revokedPeerMutationPosts = 0;
	await revokedPeer.route("**/api/orders/mutations", async route => { revokedPeerMutationPosts++; await route.continue(); });
	await revokedPeer.goto(fixture.url, { waitUntil: "networkidle" });
	await revokedPeer.getByRole("button", { name: "Cuentas y mesas" }).click();
	const revokedPeerWorkspace = revokedPeer.getByRole("region", { name: "Cuentas y mesas" });
	await revokedPeerWorkspace.getByText("No tienes permiso vigente para recuperarlo. Se conserva sin reenviar.").waitFor();
	await revokedPeerWorkspace.getByRole("button", { name: "Actualizar", exact: true }).click();
	assert.equal(revokedPeerMutationPosts, 0, "revoked confirmed-line move must not be retried by another tab");
	const revokedState = await revokedPeer.evaluate(async () => fetch("/api/orders", { cache: "no-store" }).then(response => response.json()));
	assert.equal(revokedState.accounts.find(item => item.account.id === reverseSource).draft_lines.length, 1, "revocation must not mutate account state after commit");
	assert.equal(revokedState.accounts.find(item => item.account.id === reverseDestination).draft_lines.length, 1);
	await revokedPeerWorkspace.screenshot({ path: path.join(screenshotDirectory, "orders-confirmed-line-move-revoked.png"), fullPage: true });
	assert.ok(revokedMoveBody?.idempotency_key);
	assert.equal(revokedMoveCommit.json.moved_lines[0].account_id, reverseDestination);
	await revokedPeer.close();
	console.log("PASS: confirmed-line move permission revocation blocks pending replay/reconciliation in peer tab; no duplicate mutation or account change.");
	await transferPeer.close();
	console.log("PASS: HTTPS Firefox split/join, durable same-key split recovery in peer tab, no duplicate POST, exact line/account snapshots and definitive joined-source 409.");
}

async function qualifyOrderQuote(fixture, page) {
 await page.getByRole("button", { name: "Volver al catálogo" }).click();
 await page.getByRole("heading", { name: "Crear categoría" }).waitFor();
 const currentCookies = await browserContext.cookies(fixture.url);
 const sessionCookie = currentCookies.find(cookie => cookie.name === "__Host-pvd_session");
 assert.ok(sessionCookie, "the existing authorized session must be available for the quote fixture");
 const sessionCookieHeader = `${sessionCookie.name}=${sessionCookie.value}`;
 const currentSession = await fixtureRequest(fixture, "/api/session", { cookie: sessionCookieHeader });
 if (currentSession.status !== 200) throw new Error(`quote fixture session response: ${JSON.stringify(currentSession)}`);
 await page.getByRole("button",{name:"Cuentas y mesas"}).click();
 const workspace = page.getByRole("region", { name: "Cuentas y mesas" });
 const openAccount = workspace.getByRole("button", { name: "Abrir cuenta" });
 await openAccount.click();
 for (let attempt = 0; attempt < 50 && !(await openAccount.isEnabled()); attempt++) await page.waitForTimeout(100);
 assert.equal(await openAccount.isEnabled(), true, "the new draft account should finish opening before the quote selector is used");
 await workspace.getByLabel("Producto", { exact: true }).waitFor({ state: "visible" });
 const a = { cookie: sessionCookieHeader, csrf: currentSession.json.csrf_token };
  fixtureProcess.stdin.write("seed-paid-default\n");
  let product;
  for(let i=0;i<30;i++){
   const state=await fixtureRequest(fixture,"/api/catalog",a);
   product=state.json?.products.find(p=>p.name==="Café de olla");
   if(product?.version==="2")break;
   await new Promise(resolve=>setTimeout(resolve,100));
  }
  assert.equal(product.version,"2");
  assert.equal(product.choice_groups[0].options[0].price_delta_minor,"500");
  await page.getByRole("button",{name:"Actualizar catálogo"}).click();
  const w=workspace;
  await w.getByLabel("Producto",{exact:true}).selectOption(product.id);
  await w.getByLabel("Cantidad",{exact:true}).fill("1");
  const extra=w.getByRole("checkbox",{name:/Leche/});
  assert.equal(await extra.isChecked(),true);
  await w.getByText(/Total de la línea: MXN 47\.00/).waitFor();
  await w.screenshot({path:path.join(screenshotDirectory,"orders-paid-default-visible.png")});
  await extra.uncheck();
  await w.getByText(/Total de la línea: MXN 42\.00/).waitFor();
  await w.getByRole("button",{name:"Añadir línea"}).click();
  await w.getByText(/1 × Café de olla · MXN 42\.00/).waitFor();
  let snap=await fixtureRequest(fixture,"/api/orders",a);
  const plain=snap.json.accounts.flatMap(account=>account.draft_lines).find(line=>line.product_id===product.id&&line.line_total_minor==="4200");
  assert.equal(plain.applied_options.length,0);
  await extra.check();
  await w.getByText(/Total de la línea: MXN 47\.00/).waitFor();
  await w.getByRole("button",{name:"Añadir línea"}).click();
  await w.getByText(/1 × Café de olla · MXN 47\.00/).waitFor();
  snap=await fixtureRequest(fixture,"/api/orders",a);
  const paid=snap.json.accounts.flatMap(account=>account.draft_lines).find(line=>line.product_id===product.id&&line.line_total_minor==="4700");
  assert.equal(paid.applied_options.length,1);
  const exactCafeLinesTotal=snap.json.accounts.flatMap(account=>account.draft_lines).filter(line=>line.product_id===product.id).reduce((sum,line)=>sum+BigInt(line.line_total_minor),0n);
  assert.equal(exactCafeLinesTotal.toString(),"8900");
  await w.screenshot({path:path.join(screenshotDirectory,"orders-paid-default-committed.png")});
  const price=await fixtureRequest(fixture,"/api/catalog/mutations",{...a,method:"POST",body:{operation:"product.price.modify",idempotency_key:crypto.randomUUID(),id:product.id,expected_version:"2",price_minor:"4300",currency_code:"MXN",currency_scale:2}});
  if (price.status !== 200) throw new Error(`quote fixture price response: ${JSON.stringify(price)}`);
  await page.getByRole("button",{name:"Actualizar catálogo"}).click();
  await w.getByText(/El catálogo cambió/).waitFor();
  let sent=0;
  await page.route("**/api/orders/mutations",async route=>{sent++;await route.continue()});
  await w.getByRole("button",{name:"Añadir línea"}).click();
  await w.getByRole("alert").filter({hasText:"Selecciona de nuevo"}).waitFor();
  assert.equal(sent,0);
  await w.getByRole("button",{name:"Actualizar selección"}).click();
  await w.getByText(/Total de la línea: MXN 48\.00/).waitFor();
  await page.unroute("**/api/orders/mutations");
  await page.setViewportSize({width:390,height:844});
  assert.equal(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),true);
  await w.screenshot({path:path.join(screenshotDirectory,"orders-paid-default-mobile.png")});
  await page.setViewportSize({width:1440,height:900});
  const restore=await fixtureRequest(fixture,"/api/catalog/mutations",{...a,method:"POST",body:{operation:"product.price.modify",idempotency_key:crypto.randomUUID(),id:product.id,expected_version:"3",price_minor:"4200",currency_code:"MXN",currency_scale:2}});
  if (restore.status !== 200) throw new Error(`quote fixture restore response: ${JSON.stringify(restore)}`);
  console.log("PASS: paid default visible (4700); explicit empty (4200); exact persisted lines; stale quote sends zero; updated quote (4800); responsive Firefox");
}

async function main() {
	const fixture = await waitForFixture(fixtureProcess);
	assert.match(fixture.url, /^https:\/\/127\.0\.0\.1:\d+$/);
	assert.match(fixture.credential_id, /^[0-9a-f]{32}$/);
	assert.ok(fixture.password.length >= 15);
	assert.match(fixture.read_only_credential_id, /^[0-9a-f]{32}$/);
	assert.ok(fixture.read_only_password.length >= 15);
	assert.ok(fixture.root_certificate_path);

	mkdirSync(screenshotDirectory, { recursive: true });
	const trustedProfile = await launchTrustedFirefoxContext(fixture);
	profileDirectory = trustedProfile.profile;
	browserContext = trustedProfile.context;
	const page = browserContext.pages()[0] ?? (await browserContext.newPage());
	const pageErrors = [];
	const cacheFailures = [];
	const apiStatuses = [];
	const failedRequests = [];
	const browserConsoleErrors = [];
	const externalRequests = [];
	const expectedOrigin = new URL(fixture.url).origin;
	page.on("pageerror", (error) => pageErrors.push(error.message));
	page.on("response", (response) => {
		const url = new URL(response.url());
		if (url.origin === expectedOrigin && url.pathname.startsWith("/api/")) {
			if (!response.headers()["cache-control"]?.includes("no-store")) cacheFailures.push(url.pathname);
			apiStatuses.push(`${response.request().method()} ${url.pathname} ${response.status()}`);
			if (response.status() >= 500) void response.text().then(body => process.stderr.write(`Firefox HTTPS response ${response.request().method()} ${url.pathname} ${response.status()}: ${body}\n`));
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
	assert.match(response.headers()["cache-control"], /no-store/);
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
	await qualifyShortSession(fixture, page, loginButton, browserContext);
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
	await qualifyOwnSessions(fixture, page);
	await qualifySelectiveShiftEnd(fixture, page, loginButton);
	await qualifyOrdersWorkspace(fixture, page, loginButton);
	// Reset this transient view after the orders E2E. Reloading is a safe GET
	// and keeps the authenticated session while returning to the catalog shell.
	await page.goto(fixture.url, { waitUntil: "networkidle" });
	await page.getByRole("heading", { name: "Crear categoría" }).waitFor();
	await page.screenshot({ path: path.join(screenshotDirectory, "desktop-catalog.png"), fullPage: true });
	await page.getByLabel("Nombre", { exact: true }).first().fill("Categoría Firefox");
	await page.getByRole("button", { name: "Crear categoría" }).click();
	await page.getByRole("button", { name: "Categoría Firefox" }).waitFor({ state: "visible" });
	await page.screenshot({ path: path.join(screenshotDirectory, "catalog-category-created.png"), fullPage: true });
	await page.getByLabel("Nombre", { exact: true }).first().fill("Categoría temporal");
	await page.getByRole("button", { name: "Crear categoría" }).click();
	const temporaryCategory = page.locator(".category-item", { has: page.getByRole("button", { name: "Categoría temporal" }) });
	await temporaryCategory.getByRole("button", { name: "Renombrar" }).click();
	await temporaryCategory.getByLabel("Nuevo nombre de categoría").fill("Categoría renombrada");
	await temporaryCategory.getByRole("button", { name: "Cancelar" }).click();
	await temporaryCategory.getByRole("button", { name: "Renombrar" }).click();
	await temporaryCategory.getByLabel("Nuevo nombre de categoría").fill("Categoría renombrada");
	await temporaryCategory.getByRole("button", { name: "Guardar nombre" }).click();
	await page.getByRole("button", { name: "Categoría renombrada" }).waitFor({ state: "visible" });
	await page.screenshot({ path: path.join(screenshotDirectory, "catalog-category-renamed.png"), fullPage: true });
	const renamedCategory = page.locator(".category-item", { has: page.getByRole("button", { name: "Categoría renombrada" }) });
	await renamedCategory.getByRole("button", { name: "Archivar" }).click();
	await renamedCategory.getByRole("button", { name: "Cancelar archivo" }).click();
	await renamedCategory.getByRole("button", { name: "Archivar" }).click();
	await renamedCategory.getByRole("button", { name: "Confirmar archivo" }).click();
	await page.getByRole("button", { name: "Archivados" }).click();
	await page.getByRole("button", { name: "Categoría renombrada" }).waitFor({ state: "visible" });
	const archivedCategoryID = await page.getByRole("button", { name: "Categoría renombrada" }).getAttribute("data-category-id");
	await page.screenshot({ path: path.join(screenshotDirectory, "catalog-category-archived.png"), fullPage: true });
	await page.getByRole("button", { name: "Activos" }).click();
	await page.getByLabel("Nombre", { exact: true }).first().fill("Destino Firefox");
	await page.getByRole("button", { name: "Crear categoría" }).click();
	await page.getByRole("button", { name: "Destino Firefox" }).waitFor({ state: "visible" });
	await page.getByLabel("Nombre", { exact: true }).nth(1).fill("Producto Firefox");
	await page.getByLabel("Categoría", { exact: true }).selectOption({ label: "Categoría Firefox" });
	await page.getByLabel("Precio inicial (MXN)").fill("0.00");
	await page.getByRole("button", { name: "Crear producto" }).click();
	await page.getByRole("heading", { name: "Producto Firefox" }).waitFor({ state: "visible" });
	const createdRow = page.locator(".product-row", { hasText: "Producto Firefox" });
	assert.match(await createdRow.locator(".product-price").innerText(), /MXN\s+0\.00/);
	await page.screenshot({ path: path.join(screenshotDirectory, "catalog-product-created.png"), fullPage: true });
	await createdRow.getByRole("button", { name: "Editar nombre/categoría" }).click();
	await createdRow.getByLabel("Nombre del producto").fill("Edición cancelada");
	await createdRow.getByLabel("Categoría activa").selectOption({ label: "Destino Firefox" });
	await createdRow.getByRole("button", { name: "Cancelar" }).click();
	assert.equal(await createdRow.locator(".product-description h3").innerText(), "Producto Firefox", "canceling product edit should preserve its name");
	assert.equal(await createdRow.locator(".product-description p").innerText(), "Categoría Firefox", "canceling product edit should preserve its category");
	await createdRow.getByRole("button", { name: "Editar nombre/categoría" }).click();
	await createdRow.getByLabel("Nombre del producto").fill("Producto Firefox editado");
	await createdRow.getByLabel("Categoría activa").selectOption({ label: "Destino Firefox" });
	await page.screenshot({ path: path.join(screenshotDirectory, "product-category-selector.png"), fullPage: true });
	const staleSubmit = page.evaluate(async ({ productID, categoryID }) => {
		const session = await fetch("/api/session", { credentials: "same-origin", cache: "no-store" }).then((response) => response.json());
		const response = await fetch("/api/catalog/mutations", { method: "POST", credentials: "same-origin", cache: "no-store", headers: { "Content-Type": "application/json", "X-CSRF-Token": session.csrf_token }, body: JSON.stringify({ operation: "product.update", idempotency_key: crypto.randomUUID(), id: productID, expected_version: "1", name: "Producto actualizado en paralelo", category_id: categoryID }) });
		return response.status;
	}, { productID: await createdRow.getAttribute("data-product-id"), categoryID: await page.getByRole("button", { name: "Categoría Firefox" }).getAttribute("data-category-id") });
	assert.equal(await staleSubmit, 200, "second current writer should establish the newer product version");
	await createdRow.getByRole("button", { name: "Guardar cambios" }).click();
	await page.getByRole("alert").filter({ hasText: "El registro cambió" }).waitFor({ state: "visible" });
	await page.screenshot({ path: path.join(screenshotDirectory, "catalog-product-conflict.png"), fullPage: true });
	await createdRow.getByRole("button", { name: "Cancelar" }).click();
	await page.getByRole("button", { name: "Actualizar catálogo" }).click();
	const concurrentRow = page.locator(".product-row", { hasText: "Producto actualizado en paralelo" });
	await concurrentRow.waitFor({ state: "visible" });
	await concurrentRow.getByRole("button", { name: "Editar nombre/categoría" }).click();
	await concurrentRow.getByLabel("Nombre del producto").fill("Producto Firefox editado");
	await concurrentRow.getByLabel("Categoría activa").selectOption({ label: "Destino Firefox" });
	await page.screenshot({ path: path.join(screenshotDirectory, "product-category-selector.png"), fullPage: true });
	await concurrentRow.getByRole("button", { name: "Guardar cambios" }).click();
	await page.getByRole("heading", { name: "Producto Firefox editado" }).waitFor({ state: "visible" });
	const editedRow = page.locator(".product-row", { hasText: "Producto Firefox editado" });
	assert.match(await editedRow.locator(".product-price").innerText(), /MXN\s+0\.00/, "category/name edit must preserve exact initial price");
	assert.equal(await editedRow.locator(".product-description p").innerText(), "Destino Firefox");
	await page.screenshot({ path: path.join(screenshotDirectory, "catalog-product-reassigned.png"), fullPage: true });
	await page.getByRole("button", { name: "Categoría Firefox" }).click();
	assert.equal(await page.getByRole("heading", { name: "Producto Firefox editado" }).count(), 0, "source category filter should no longer include reassigned product");
	await page.screenshot({ path: path.join(screenshotDirectory, "catalog-filter-source.png"), fullPage: true });
	await page.getByRole("button", { name: "Destino Firefox" }).click();
	await page.getByRole("heading", { name: "Producto Firefox editado" }).waitFor({ state: "visible" });
	await page.screenshot({ path: path.join(screenshotDirectory, "catalog-filter-destination.png"), fullPage: true });
	await page.getByLabel("Nombre", { exact: true }).nth(1).fill("Producto duplicado");
	await page.getByLabel("Categoría", { exact: true }).selectOption({ label: "Destino Firefox" });
	await page.getByLabel("Precio inicial (MXN)").fill("1.00");
	await page.getByRole("button", { name: "Crear producto" }).click();
	await page.getByRole("heading", { name: "Producto duplicado" }).waitFor({ state: "visible" });
	const originalEditedRow = page.locator(".product-row", { hasText: "Producto Firefox editado" });
	await originalEditedRow.getByRole("button", { name: "Editar nombre/categoría" }).click();
	await originalEditedRow.getByLabel("Nombre del producto").fill("Producto duplicado");
	await originalEditedRow.getByRole("button", { name: "Guardar cambios" }).click();
	await page.getByRole("alert").filter({ hasText: "Ya existe un registro activo" }).waitFor({ state: "visible" });
	await originalEditedRow.getByRole("button", { name: "Cancelar" }).click();
	await page.getByRole("button", { name: "Todos los productos" }).click();
	const staleResponse = await page.evaluate(async ({ productID, categoryID }) => {
		const session = await fetch("/api/session", { credentials: "same-origin", cache: "no-store" }).then((response) => response.json());
		const response = await fetch("/api/catalog/mutations", { method: "POST", credentials: "same-origin", cache: "no-store", headers: { "Content-Type": "application/json", "X-CSRF-Token": session.csrf_token }, body: JSON.stringify({ operation: "product.update", idempotency_key: crypto.randomUUID(), id: productID, expected_version: "1", name: "Versión obsoleta", category_id: categoryID }) });
		return { status: response.status, body: await response.text() };
	}, { productID: await editedRow.getAttribute("data-product-id"), categoryID: await page.getByRole("button", { name: "Destino Firefox" }).getAttribute("data-category-id") });
	assert.equal(staleResponse.status, 409, `stale product version should return 409: ${staleResponse.body}`);
	assert.match(staleResponse.body, /El registro cambió/);
	const archivedDestinationResponse = await page.evaluate(async ({ productID, categoryID }) => {
		const session = await fetch("/api/session", { credentials: "same-origin", cache: "no-store" }).then((response) => response.json());
		const response = await fetch("/api/catalog/mutations", { method: "POST", credentials: "same-origin", cache: "no-store", headers: { "Content-Type": "application/json", "X-CSRF-Token": session.csrf_token }, body: JSON.stringify({ operation: "product.update", idempotency_key: crypto.randomUUID(), id: productID, expected_version: "3", name: "Producto Firefox editado", category_id: categoryID }) });
		return { status: response.status, body: await response.text() };
	}, { productID: await editedRow.getAttribute("data-product-id"), categoryID: archivedCategoryID });
	assert.equal(archivedDestinationResponse.status, 400, `archived category destination should be rejected: ${archivedDestinationResponse.body}`);
	await page.screenshot({ path: path.join(screenshotDirectory, "catalog-product-edited.png"), fullPage: true });
	await editedRow.getByRole("button", { name: "Cambiar precio" }).click();
	const priceInput = editedRow.getByLabel("Nuevo precio (MXN)");
	await priceInput.fill("18.375");
	await editedRow.getByRole("button", { name: "Guardar precio" }).click();
	await page.getByText("Escribe un precio MXN válido con hasta dos decimales.").waitFor();
	await editedRow.getByRole("button", { name: "Cancelar" }).click();
	await editedRow.getByRole("button", { name: "Cambiar precio" }).click();
	await priceInput.fill("18.37");
	await page.screenshot({ path: path.join(screenshotDirectory, "price-desktop.png"), fullPage: true });
	await editedRow.getByRole("button", { name: "Guardar precio" }).click();
	await editedRow.locator(".product-price").filter({ hasText: "18.37" }).waitFor();
	assert.equal(await editedRow.locator(".product-description p").innerText(), "Destino Firefox");
	await page.setViewportSize({ width: 390, height: 844 });
	await editedRow.getByRole("button", { name: "Cambiar precio" }).click();
	await priceInput.fill("0");
	await page.screenshot({ path: path.join(screenshotDirectory, "price-mobile.png"), fullPage: true });
	assert.equal(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), true);
	await editedRow.getByRole("button", { name: "Guardar precio" }).click();
	await editedRow.locator(".product-price").filter({ hasText: "0.00" }).waitFor();
	await page.setViewportSize({ width: 1280, height: 900 });
	await editedRow.getByRole("button", { name: "Archivar" }).click();
	await editedRow.getByRole("button", { name: "Cancelar archivo" }).click();
	await editedRow.getByRole("button", { name: "Archivar" }).click();
	await editedRow.getByRole("button", { name: "Confirmar archivo" }).click();
	await page.getByRole("heading", { name: "Producto Firefox editado" }).waitFor({ state: "detached" });
	await page.getByRole("button", { name: "Archivados" }).click();
	await page.getByRole("heading", { name: "Producto Firefox editado" }).waitFor({ state: "visible" });
	await page.screenshot({ path: path.join(screenshotDirectory, "catalog-product-archived.png"), fullPage: true });
	await page.getByRole("button", { name: "Activos" }).click();

	await page.getByRole("button", { name: "Panadería" }).click();
	await page.getByRole("heading", { name: "Concha" }).waitFor({ state: "visible" });
	await qualifyStaleEdits(fixture, page);
	await page.locator("#new-category").fill("Borrador categoría independiente");
	await page.locator("#new-product").fill("Producto independiente");
	await page.locator("#new-product-category").selectOption({ label: "Panadería" });
	await page.getByLabel("Precio inicial (MXN)").fill("1.23");
	await page.getByRole("button", { name: "Crear categoría" }).click();
	await page.getByRole("button", { name: "Borrador categoría independiente" }).waitFor();
	assert.equal(await page.locator("#new-product").inputValue(), "Producto independiente");
	await page.locator("#new-category").fill("Segunda categoría pendiente");
	await page.getByRole("button", { name: "Crear producto" }).click();
	await page.getByRole("heading", { name: "Producto independiente" }).waitFor();
	assert.equal(await page.locator("#new-category").inputValue(), "Segunda categoría pendiente");
	console.log("PASS: category and product creation drafts are independent.");
	assert.equal(await page.getByRole("heading", { name: "Agua de jamaica" }).isVisible(), true, "the conflict regression restores and reloads the original seed product");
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
	const mobileCategoryItem = page.locator(".category-item", { has: page.getByRole("button", { name: "Destino Firefox" }) });
	assert.equal(await mobileCategoryItem.getByRole("button", { name: "Renombrar" }).isVisible(), true, "category rename control should be reachable on mobile");
	assert.equal(await mobileCategoryItem.getByRole("button", { name: "Archivar" }).isVisible(), true, "category archive control should be reachable on mobile");

	await search.fill("café");
	// Suspend a real, already authorized response while server state changes.
	await page.locator("#new-product").fill("Borrador privado");
	await page.evaluate(() => {
		const original = window.fetch;
		window.fetch = async (...args) => {
			const response = await original(...args);
			if (new URL(String(args[0]), location.href).pathname === "/api/catalog") {
				window.fetch = original;
				await new Promise((resolve) => { window.releaseCatalog = resolve; });
			}
			return response;
		};
	});
	await page.getByRole("button", { name: "Actualizar catálogo" }).click();
	await page.waitForFunction(() => typeof window.releaseCatalog === "function");
	fixtureProcess.stdin.write("expire\n");
	await page.getByText("La sesión terminó. Vuelve a iniciar sesión para consultar el catálogo.").waitFor({ timeout: 7500 });
	await page.evaluate(() => window.releaseCatalog());
	await page.evaluate(() => new Promise((resolve) => requestAnimationFrame(() => requestAnimationFrame(resolve))));
	assert.equal(await page.locator(".product-row, #new-product").count(), 0);
	assert.equal(await page.locator("#credential-id").inputValue(), "");
	assert.equal(await page.evaluate(async () => (await fetch("/api/catalog")).status), 401);
	await page.screenshot({ path: path.join(screenshotDirectory, "expired-session.png"), fullPage: true });
	await page.getByLabel("Identificador de acceso").fill(fixture.read_only_credential_id);
	await page.getByLabel("Contraseña").fill(fixture.read_only_password);
	await page.getByRole("button", { name: "Iniciar sesión" }).click();
	await page.getByRole("heading", { name: "Catálogo" }).waitFor({ state: "visible" });
	await page.getByRole("heading", { name: "Agua de jamaica" }).waitFor({ state: "visible" });
	assert.equal(await page.getByRole("heading", { name: "Crear categoría" }).count(), 0, "read-only user must not see category creation");
	assert.equal(await page.getByRole("heading", { name: "Crear producto" }).count(), 0, "read-only user must not see product creation");
	assert.equal(await page.getByRole("button", { name: "Editar nombre/categoría" }).count(), 0, "read-only user must not see edit controls");
	assert.equal(await page.getByRole("button", { name: "Archivar" }).count(), 0, "read-only user must not see archive controls");
	assert.equal(await page.getByRole("button", { name: "Renombrar" }).count(), 0, "read-only user must not see category edit controls");
	await page.screenshot({ path: path.join(screenshotDirectory, "read-only-catalog.png"), fullPage: true });
	await page.getByRole("button", { name: "Mis sesiones", exact: true }).click();
	const readOnlySessions = page.getByRole("region", { name: "Mis sesiones activas" });
	await readOnlySessions.getByText("Esta sesión", { exact: true }).waitFor();
	assert.equal(await readOnlySessions.locator(".session-card").count(), 1);
	assert.equal(await readOnlySessions.getByRole("button", { name: /Revocar sesión/ }).count(), 0);
	await readOnlySessions.screenshot({ path: path.join(screenshotDirectory, "own-sessions-read-only.png") });
	await page.getByRole("button", { name: "Ocultar mis sesiones" }).click();
	assert.equal(await page.getByRole("button", { name: "Cambiar precio" }).count(), 0);
	const readOnlyMutationResults = await page.evaluate(async () => {
		const session = await fetch("/api/session", { credentials: "same-origin", cache: "no-store" }).then((response) => response.json());
		const before = await fetch("/api/catalog", { credentials: "same-origin", cache: "no-store" }).then((response) => response.json());
		const product = before.products[0];
		const requests = [
			{ operation: "product.price.modify", idempotency_key: crypto.randomUUID(), id: product.id, expected_version: product.version, price_minor: "123", currency_code: "MXN", currency_scale: 2 },
			{ operation: "category.create", idempotency_key: crypto.randomUUID(), name: "No autorizado" },
			{ operation: "product.update", idempotency_key: crypto.randomUUID(), id: product.id, expected_version: product.version, name: "No autorizado", category_id: product.category_id },
			{ operation: "product.archive", idempotency_key: crypto.randomUUID(), id: product.id, expected_version: product.version },
		];
		const statuses = [];
		for (const command of requests) {
			const response = await fetch("/api/catalog/mutations", { method: "POST", credentials: "same-origin", cache: "no-store", headers: { "Content-Type": "application/json", "X-CSRF-Token": session.csrf_token }, body: JSON.stringify(command) });
			statuses.push(response.status);
		}
		const after = await fetch("/api/catalog", { credentials: "same-origin", cache: "no-store" }).then((response) => response.json());
		return { statuses, before: { categories: before.categories, products: before.products }, after: { categories: after.categories, products: after.products } };
	});
	assert.deepEqual(readOnlyMutationResults.statuses, [403, 403, 403, 403], "read-only HTTPS mutations with valid CSRF must be denied by the server");
	assert.deepEqual(readOnlyMutationResults.after, readOnlyMutationResults.before, "read-only denials must not change catalog data");
	await page.getByRole("button", { name: "Cerrar sesión" }).click();
	await page.getByRole("heading", { name: "Iniciar sesión" }).waitFor({ state: "visible" });
	await page.getByLabel("Identificador de acceso").fill(fixture.credential_id);
	await page.getByLabel("Contraseña").fill(fixture.password);
	await page.getByRole("button", { name: "Iniciar sesión" }).click();
	await page.getByRole("heading", { name: "Catálogo" }).waitFor({ state: "visible" });
	await page.getByRole("heading", { name: "Concha" }).waitFor({ state: "visible" });

	assert.equal(await page.locator("#new-product").inputValue(), "");
	assert.equal(await page.locator("#product-search").inputValue(), "");
	await page.setViewportSize({ width: 1440, height: 900 });
	await page.locator("#new-product").fill("Borrador sin conexión");
	await browserContext.setOffline(true);
	await page.getByRole("button", { name: "Reintentar conexión" }).waitFor({ timeout: 10000 });
	assert.equal(await page.locator(".product-row, #new-product").count(), 0);
	await page.screenshot({ path: path.join(screenshotDirectory, "offline-locked.png"), fullPage: true });
	await browserContext.setOffline(false);
	await page.getByRole("button", { name: "Reintentar conexión" }).click();
	await agua.waitFor();
	assert.equal(await page.locator("#new-product").inputValue(), "");
	await page.getByRole("heading", { name: "Producto duplicado" }).waitFor();
	await page.locator("#new-product").fill("No restaurar");
	// Headless Firefox can keep both tabs visible. Drive only the visibility
	// transition, leaving the browser network, cookies and server untouched.
	await page.evaluate(() => {
		Object.defineProperty(document, "hidden", { configurable: true, value: true });
		document.dispatchEvent(new Event("visibilitychange"));
	});
	await page.locator("#new-product").waitFor({ state: "detached" });
	assert.equal(await page.locator(".product-row, #new-product").count(), 0);
	await page.evaluate(() => {
		delete document.hidden;
		document.dispatchEvent(new Event("visibilitychange"));
	});
	await agua.waitFor();
	assert.equal(await page.locator("#new-product").inputValue(), "");
	// Another login replaces the shared cookie while the operator has a draft.
	await page.locator("#new-product").fill("No transferir a otra identidad");
	const switched = await page.evaluate(async ({credential_id, password}) => {
		const csrf = await fetch("/api/csrf", {cache:"no-store"}).then(r => r.json());
		const result = await fetch("/api/login", {
			method:"POST", credentials:"same-origin", cache:"no-store",
			headers:{"Content-Type":"application/json","X-CSRF-Token":csrf.csrf_token},
			body: JSON.stringify({credential_id, password}),
		});
		window.dispatchEvent(new Event("focus"));
		return result.status;
	}, {credential_id:fixture.read_only_credential_id, password:fixture.read_only_password});
	assert.equal(switched, 200);
	const switchedCookies = await browserContext.cookies(fixture.url);
	const switchedSessionCookie = switchedCookies.find(cookie => cookie.name === "__Host-pvd_session");
	assert.ok(switchedSessionCookie, "the read-only identity switch must issue a scoped session cookie");
	const switchedCookie = `${switchedSessionCookie.name}=${switchedSessionCookie.value}`;
	await page.getByRole("heading", {name:"Iniciar sesión"}).waitFor({timeout:8000});
	const switchedSession = await fixtureRequest(fixture, "/api/session", { cookie: switchedCookie });
	assert.equal(switchedSession.status, 200, `the identity switch should leave its earlier read-only session independently revocable before explicit logout: ${JSON.stringify(switchedSession.json)}`);
	assert.equal(await page.locator(".product-row, #new-product").count(), 0);
	await page.reload();
	await agua.waitFor();
	assert.equal(await page.locator("#new-product").count(), 0);
	await page.goto(fixture.url + "/?history=1");
	await agua.waitFor();
	await page.getByRole("button", { name: "Cerrar sesión" }).click();
	await page.getByRole("heading", { name: "Iniciar sesión" }).waitFor();
	await page.goBack();
	await page.getByRole("heading", { name: "Iniciar sesión" }).waitFor();
	assert.equal(await page.locator(".product-row").count(), 0);
	await page.getByLabel("Identificador de acceso").fill(fixture.credential_id);
	await page.getByLabel("Contraseña").fill(fixture.password);
	await loginButton.click();
	await agua.waitFor();
	await agua.getByRole("button", { name: "Cambiar precio" }).click();
	await agua.getByLabel("Nuevo precio (MXN)").fill("999.99");
	fixtureProcess.stdin.write("catalog.price.modify\n");
	await page.getByRole("button", { name: "Cambiar precio" }).first().waitFor({ state: "detached", timeout: 8000 });
	await agua.waitFor();
	assert.equal(await page.getByLabel("Nuevo precio (MXN)").count(), 0);
	assert.match(await agua.locator(".product-price").innerText(), /47\.50/);
	await agua.getByRole("button", { name: "Editar nombre/categoría" }).waitFor();
	await page.screenshot({ path: path.join(screenshotDirectory, "price-permission-revoked.png"), fullPage: true });
	await page.locator("#new-category").fill("Descartar");
	fixtureProcess.stdin.write("catalog.read\n");
	await page.evaluate(() => window.dispatchEvent(new Event("focus")));
	await page.getByRole("heading", { name: "Estación de preparación" }).waitFor({ timeout: 8000 });
	assert.equal(await page.locator(".product-row, #new-category").count(), 0);
	assert.equal(await page.evaluate(async () => (await fetch("/api/catalog")).status), 403);
	await page.getByRole("button", { name: "Estación de preparación" }).waitFor();
	await page.screenshot({ path: path.join(screenshotDirectory, "catalog-read-revoked-station-only.png"), fullPage: true });
	fixtureProcess.stdin.write("revoke\n");
	await page.getByText("La sesión terminó. Vuelve a iniciar sesión para consultar el catálogo.").waitFor({ timeout: 8000 });
	assert.equal(await page.evaluate(async () => (await fetch("/api/session")).status), 401);
	await page.screenshot({ path: path.join(screenshotDirectory, "credential-revoked.png"), fullPage: true });
	await page.getByLabel("Identificador de acceso").fill(fixture.read_only_credential_id);
	await page.getByLabel("Contraseña").fill(fixture.read_only_password);
	await loginButton.click();
	await agua.waitFor();
	assert.equal(await page.locator("#new-category").count(), 0);
	console.log("PASS: idle expiry, delayed response, identity isolation, offline recovery, simulated visibility, cookie switch, reload/back, permission and credential revocation.");
	await page.getByRole("button", { name: "Cerrar sesión" }).click();
	await page.getByRole("heading", { name: "Iniciar sesión" }).waitFor({ state: "visible" });
	assert.equal((await browserContext.cookies(fixture.url)).some((cookie) => cookie.name === "__Host-pvd_session"), false);
	assert.deepEqual(cacheFailures, []);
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
			const code = await Promise.race([
				new Promise((resolve) => fixtureProcess.once("exit", resolve)),
				new Promise((resolve) => setTimeout(() => resolve("shutdown-timeout"), 2000)),
			]);
			if (code === "shutdown-timeout" && fixtureProcess.exitCode === null && fixtureProcess.signalCode === null) {
				fixtureProcess.kill("SIGTERM");
				await new Promise((resolve) => fixtureProcess.once("exit", resolve));
			}
			if (code !== 0) throw new Error(`synthetic fixture did not shut down cleanly (${code})`);
		}
	}
}
