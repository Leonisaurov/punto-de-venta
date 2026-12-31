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

async function main() {
	const fixture = await waitForFixture(fixtureProcess);
	assert.match(fixture.url, /^https:\/\/127\.0\.0\.1:\d+$/);
	assert.match(fixture.credential_id, /^[0-9a-f]{32}$/);
	assert.ok(fixture.password.length >= 15);
	assert.match(fixture.read_only_credential_id, /^[0-9a-f]{32}$/);
	assert.ok(fixture.read_only_password.length >= 15);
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

 await page.goto(fixture.url);
 await page.getByLabel("Identificador de acceso").fill(fixture.credential_id);
 await page.getByLabel("Contraseña").fill(fixture.password);
 await page.getByRole("button",{name:"Iniciar sesión"}).click();
 const name="Categoría con confirmación perdida";
 const section=page.getByRole("region",{name:"Crear categoría"});
 await section.getByLabel("Nombre").fill(name);
 let firstKey, created, auth, originalBody;
 await page.route("**/api/catalog/mutations",async route=>{
  const headers=await route.request().allHeaders(),body=route.request().postDataJSON();
  firstKey=body.idempotency_key; originalBody=body;
  auth={cookie:headers.cookie,csrf:headers["x-csrf-token"]};
  const result=await fixtureRequest(fixture,"/api/catalog/mutations",{...auth,method:"POST",body});
  assert.equal(result.status,200);
  created=result.json;
  await route.abort("failed");
 });
 await section.getByRole("button",{name:"Crear categoría"}).click();
 await page.getByText(/conexión/i).first().waitFor();
 assert.ok(created?.id);
 await page.unroute("**/api/catalog/mutations");
 // A same-authority independent command renames the committed record before retry.
 const renamed=await fixtureRequest(fixture,"/api/catalog/mutations",{...auth,method:"POST",body:{operation:"category.update",idempotency_key:crypto.randomUUID(),id:created.id,expected_version:created.version,name:"Categoría renombrada en paralelo"}});
 assert.equal(renamed.status,200);
 await page.reload();
 await section.getByLabel("Nombre").waitFor();
 await page.screenshot({path:path.join(screenshotDirectory,"after-reload.png")});
 const recovery=page.getByRole("button",{name:"Comprobar cambio pendiente"});
 if (await recovery.count()) {
  const other=await fixtureLogin(fixture,fixture.read_only_credential_id,fixture.read_only_password);
  const denied=await fixtureRequest(fixture,"/api/catalog/reconcile",{...other,method:"POST",body:originalBody});
  assert.equal(denied.status,403);
  const wrongCSRF=await fixtureRequest(fixture,"/api/catalog/reconcile",{...auth,csrf:"invalid",method:"POST",body:originalBody});
  assert.equal(wrongCSRF.status,403);
  const wrong=await fixtureRequest(fixture,"/api/catalog/reconcile",{...auth,method:"POST",body:{...originalBody,name:"Otro contenido"}});
  assert.equal(wrong.status,200); assert.equal(wrong.json.confirmed,false);
  console.log("reconcile_readonly="+denied.status+" reconcile_bad_csrf="+wrongCSRF.status+" wrong_fingerprint_confirmed="+wrong.json.confirmed);
  assert.equal(await section.getByRole("button",{name:"Crear categoría"}).isEnabled(),false);
  await recovery.click();
  await page.getByText(/Cambio pendiente confirmado/).waitFor();
  const state=await fixtureRequest(fixture,"/api/catalog",{...auth});
  assert.equal(state.json.categories.filter(row=>row.name===name).length,0);
  assert.equal(state.json.categories.filter(row=>row.id===created.id).length,1);
  console.log("PASS committed intent reconciled after reload; original category still renamed, no duplicate");
  await page.screenshot({path:path.join(screenshotDirectory,"reconciled.png")});
  // A request that never reached the server must remain pending after a read-only
  // check. Only an explicit retry can dispatch the exact captured key.
  let neverSent, attempts=0;
  await page.route("**/api/catalog/mutations",async route=>{attempts++;neverSent=route.request().postDataJSON();await route.abort("failed")});
  await section.getByLabel("Nombre").fill("Categoría no enviada");
  await section.getByRole("button",{name:"Crear categoría"}).click();
  await page.getByText(/No se pudo verificar el acceso/).waitFor();
  await page.unroute("**/api/catalog/mutations");
  await page.reload();
  await page.getByRole("button",{name:"Comprobar cambio pendiente"}).click();
  await page.getByText(/El cambio sigue sin confirmación/).waitFor();
  const beforeRetry=await fixtureRequest(fixture,"/api/catalog",{...auth});
  assert.equal(beforeRetry.json.categories.some(row=>row.name==="Categoría no enviada"),false);
  await page.route("**/api/catalog/mutations",async route=>{attempts++;assert.deepEqual(route.request().postDataJSON(),neverSent);await route.continue()});
  await page.getByRole("button",{name:"Reintentar el mismo cambio"}).click();
  await page.getByText("Cambio pendiente confirmado.",{exact:true}).waitFor();
  const afterRetry=await fixtureRequest(fixture,"/api/catalog",{...auth});
  assert.equal(afterRetry.json.categories.filter(row=>row.name==="Categoría no enviada").length,1);
  assert.equal(attempts,2);
  console.log("PASS pre-send failure: read-only check sent zero mutations; explicit retry preserved key and created one category");
 } else {
  let secondKey;
  await page.route("**/api/catalog/mutations",async route=>{secondKey=route.request().postDataJSON().idempotency_key;await route.continue()});
  await section.getByLabel("Nombre").fill(name);
  const retry=page.waitForResponse(r=>r.url().endsWith("/api/catalog/mutations")&&r.request().method()==="POST");
  await section.getByRole("button",{name:"Crear categoría"}).click();
  const res=await retry;
  const state=await fixtureRequest(fixture,"/api/catalog",{...auth});
  console.log("initial_commit=200 retry_status="+res.status()+" same_key="+(firstKey===secondKey)+" original_renamed="+state.json.categories.some(row=>row.id===created.id&&row.name==="Categoría renombrada en paralelo")+" newly_created="+state.json.categories.filter(row=>row.name===name).length);
  await page.screenshot({path:path.join(screenshotDirectory,"duplicate.png")});
  assert.equal(firstKey,secondKey,"retry must not issue a new mutation key after ambiguous commit");
 }

}
try {
	await main();
	console.log("PASS trusted HTTPS catalog recovery");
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
