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
 await page.getByRole("button",{name:"Cuentas y mesas"}).click();
 const w=page.getByRole("region",{name:"Cuentas y mesas"});
 await w.getByRole("button",{name:"Abrir cuenta"}).click();
 await w.getByLabel("Producto",{exact:true}).selectOption({label:"Café de olla · MXN 42.00"});
 await w.getByRole("button",{name:"Añadir línea"}).click();
 await w.getByText(/1 × Café de olla · MXN 42\.00/).waitFor();
 const old=await page.evaluate(()=>fetch("/api/orders").then(r=>r.json()));
 let body;
 await page.route("**/api/orders/mutations",async route=>{body=route.request().postDataJSON();await route.continue()});
 page.once("dialog",d=>d.accept("9223372036854775807"));
 const response=page.waitForResponse(r=>r.url().endsWith("/api/orders/mutations")&&r.request().method()==="POST");
 await w.getByRole("button",{name:"Editar cantidad"}).click();
 const res=await response;
 console.log("overflow status="+res.status()+" code="+(await res.json()).code);
 await w.getByRole("alert").waitFor();
 await w.screenshot({path:path.join(screenshotDirectory,"overflow.png")});
 const pending=await page.evaluate(async()=>{const db=await new Promise((resolve,reject)=>{const r=indexedDB.open("punto-de-venta-synthetic-pending-v1",1);r.onsuccess=()=>resolve(r.result);r.onerror=()=>reject(r.error)});return await new Promise((resolve,reject)=>{const r=db.transaction("commands","readonly").objectStore("commands").get("order");r.onsuccess=()=>{resolve(!!r.result);db.close()};r.onerror=()=>reject(r.error)})});
 const after=await page.evaluate(()=>fetch("/api/orders").then(r=>r.json()));
 assert.deepEqual(after,old);
 console.log("unchanged account="+(after.accounts[0].total_minor==="4200")+" durable_pending="+pending+" open_account_enabled="+await w.getByRole("button",{name:"Abrir cuenta"}).isEnabled());
 assert.equal(res.status(),400);
 assert.equal(pending,false);
 await w.getByRole("button",{name:"Abrir cuenta"}).waitFor();
 page.once("dialog",d=>d.accept("2"));
 await w.getByRole("button",{name:"Editar cantidad"}).click();
 await w.getByText(/2 × Café de olla · MXN 84\.00/).waitFor();
 console.log("PASS corrected quantity accepted after definitive rejection");
}
try {
	await main();
	console.log("PASS trusted HTTPS rejection recovery");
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
