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
 await page.getByRole("button",{name:"Cuentas y mesas"}).waitFor();
 const session=await page.evaluate(()=>fetch("/api/session").then(r=>r.json()));
 const cookie=(await browserContext.cookies()).find(c=>c.name==="__Host-pvd_session");
 assert.ok(cookie);
 const auth={cookie:cookie.name+"="+cookie.value,csrf:session.csrf_token};
 let release;
 const gate=new Promise(resolve=>release=resolve);
 // Hold periodic session probe until after the catalog refresh and observation.
 await page.route("**/api/session", async route=>{await gate;await route.continue().catch(()=>{})});
 fixtureProcess.stdin.write("orders.table.manage\n");
 let confirmed=false;
 for(let attempt=0;attempt<40;attempt++){
  const state=await fixtureRequest(fixture,"/api/catalog",auth);
  if(state.status===200 && !state.json.permissions.includes("orders.table.manage")){confirmed=true;break;}
  await new Promise(r=>setTimeout(r,50));
 }
 assert.ok(confirmed,"real fixture permission revocation not observed");
 const refreshed=page.waitForResponse(r=>r.url().includes("/api/catalog?")&&r.status()===200);
 await page.getByRole("button",{name:"Actualizar catálogo"}).click();
 await refreshed;
 await page.getByRole("button",{name:"Actualizar catálogo"}).waitFor();
 await page.getByRole("button",{name:"Cuentas y mesas"}).click();
 const w=page.getByRole("region",{name:"Cuentas y mesas"});
 const open=w.getByRole("button",{name:"Abrir cuenta"});
 let contextual=false;
 try {await open.evaluate(el=>el.disabled);await page.waitForFunction(()=>Array.from(document.querySelectorAll("button")).some(b=>b.textContent.trim()==="Abrir cuenta"&&!b.disabled),{},{timeout:1800}); contextual=true;}catch{}
 console.log("catalog refresh while /api/session held: permitted open_account_enabled="+contextual);
 await w.screenshot({path:path.join(screenshotDirectory,"context-after-refresh.png")});
 release();
 await page.unroute("**/api/session");
 await page.waitForFunction(()=>Array.from(document.querySelectorAll("button")).some(b=>b.textContent.trim()==="Abrir cuenta"&&!b.disabled),{},{timeout:8000});
 const tableCreate=w.getByRole("button",{name:"Crear mesa"});
 const available=await tableCreate.count()>0 && await tableCreate.isEnabled();
 let status=null;
 if(available){
  await w.getByLabel("Nombre de mesa").fill("Mesa sin permiso");
  const rsp=page.waitForResponse(r=>r.url().endsWith("/api/orders/mutations")&&r.request().method()==="POST");
  await tableCreate.click();
  status=(await rsp).status();
  await w.getByRole("alert").waitFor();
 }
 const durable=await page.evaluate(async()=>{const db=await new Promise((resolve,reject)=>{const r=indexedDB.open("punto-de-venta-synthetic-pending-v1",1);r.onsuccess=()=>resolve(r.result);r.onerror=()=>reject(r.error)});return await new Promise((resolve,reject)=>{const r=db.transaction("commands","readonly").objectStore("commands").get("order");r.onsuccess=()=>{resolve(!!r.result);db.close()};r.onerror=()=>reject(r.error)})});
 console.log("revoked table control available="+available+" POST="+status+" durable_pending="+durable+" open_account_enabled="+await open.isEnabled());
 await w.screenshot({path:path.join(screenshotDirectory,"permission-state.png")});
 assert.equal(contextual,true,"catalog refresh discarded still-valid orders context");
 assert.equal(available,false,"UI offered forbidden operation");
 assert.equal(durable,false,"forbidden action poisoned durable queue");
 await open.click();
 await w.getByLabel("Cuenta seleccionada").waitFor();
 console.log("PASS permitted account creation without table management");
 async function revokeAndRefresh(permission) {
  fixtureProcess.stdin.write(permission+"\n");
  let denied=false;
  for(let n=0;n<40;n++){
   const state=await fixtureRequest(fixture,"/api/catalog",auth);
   if(state.status===200 && !state.json.permissions.includes(permission)){denied=true;break;}
   await new Promise(r=>setTimeout(r,50));
  }
  assert.ok(denied,"permission revocation not observed: "+permission);
  const refresh=page.getByRole("button",{name:"Actualizar catálogo"});
  await refresh.click();
  await refresh.waitFor();
  const nav=page.getByRole("button",{name:"Cuentas y mesas",exact:true});
  if(await nav.count()) await nav.click();
  await w.getByLabel("Cuenta seleccionada").waitFor();
 }
 await revokeAndRefresh("orders.table.assign");
 assert.equal(await w.getByLabel("Mesa",{exact:true}).isEnabled(),false);
 assert.equal(await open.isEnabled(),true);
 console.log("PASS table assignment disabled, independent draft editing retained");
	// Commit a real split and drop its response, then revoke edit permission.
	// The exact split intent must remain durable and must not be replayed.
	await open.click();
	await w.getByLabel("Cuenta seleccionada").waitFor();
	const catalogState=await fixtureRequest(fixture,"/api/catalog",auth);
	const plainProduct=catalogState.json.products.find(item=>item.active&&item.choice_groups.length===0);
	assert.ok(plainProduct,"fixture needs a product without mandatory choices");
	await w.getByLabel("Producto",{exact:true}).selectOption(plainProduct.id);
	await w.getByLabel("Cantidad").fill("1");
	await w.getByRole("button",{name:"Añadir línea"}).click();
	await w.getByText(new RegExp(`1 × ${plainProduct.name}`)).waitFor();
	const accountsBeforeSplit=await w.getByLabel("Cuenta seleccionada").locator("option").count();
	await w.getByRole("checkbox",{name:new RegExp(`Dividir ${plainProduct.name} · 1`)}).check();
	let attempted=0;
	let splitKey="";
	await page.route("**/api/orders/mutations",async route=>{
	 const body=route.request().postDataJSON();
	 if(body.operation!=="account.draft.split") return route.continue();
	 attempted++;splitKey=body.idempotency_key;
	 const headers=await route.request().allHeaders();
	 const committed=await fixtureRequest(fixture,"/api/orders/mutations",{method:"POST",cookie:headers.cookie,csrf:headers["x-csrf-token"],body});
	 assert.equal(committed.status,200);
	 await route.abort("failed");
	});
	await w.getByRole("button",{name:"Dividir líneas seleccionadas"}).click();
	await w.getByText("Hay un cambio pendiente de confirmación.",{exact:false}).waitFor();
	assert.equal(attempted,1);
 await revokeAndRefresh("orders.draft.edit");
 await w.getByText("No tienes permiso vigente para recuperarlo. Se conserva sin reenviar.",{exact:false}).waitFor();
 assert.equal(await w.getByRole("button",{name:"Recuperar o reintentar"}).count(),0);
 assert.equal(await open.isEnabled(),false);
 assert.equal(await w.getByLabel("Cuenta seleccionada").locator("option").count(),accountsBeforeSplit+1,"committed split creates exactly one destination even while edit is revoked");
 await w.getByRole("button",{name:"Actualizar",exact:true}).click();
 await page.waitForTimeout(150);
 assert.equal(attempted,1);
 const pendingStill=await page.evaluate(async()=>{const db=await new Promise((resolve,reject)=>{const r=indexedDB.open("punto-de-venta-synthetic-pending-v1",1);r.onsuccess=()=>resolve(r.result);r.onerror=()=>reject(r.error)});return await new Promise((resolve,reject)=>{const r=db.transaction("commands","readonly").objectStore("commands").get("order");r.onsuccess=()=>{resolve(!!r.result);db.close()};r.onerror=()=>reject(r.error)})});
 assert.equal(pendingStill,true);
	const pendingBody=await page.evaluate(async()=>{const db=await new Promise((resolve,reject)=>{const r=indexedDB.open("punto-de-venta-synthetic-pending-v1",1);r.onsuccess=()=>resolve(r.result);r.onerror=()=>reject(r.error)});return await new Promise((resolve,reject)=>{const r=db.transaction("commands","readonly").objectStore("commands").get("order");r.onsuccess=()=>{resolve(r.result?.body);db.close()};r.onerror=()=>reject(r.error)})});
	assert.equal(pendingBody.operation,"account.draft.split");
	assert.equal(pendingBody.idempotency_key,splitKey);
 await w.screenshot({path:path.join(screenshotDirectory,"revoked-pending-retained.png")});
	console.log("PASS committed split response lost, current draft permission revoked, original exact key retained without replay; POST attempts="+attempted+" durable_pending="+pendingStill);


}
try {
	await main();
	console.log("PASS trusted HTTPS permission separation");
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
