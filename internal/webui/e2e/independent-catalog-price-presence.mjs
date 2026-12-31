import assert from "node:assert/strict";
import { spawn, execFileSync } from "node:child_process";
import { mkdtempSync, mkdirSync, readFileSync, rmSync } from "node:fs";
import https from "node:https";
import os from "node:os";
import path from "node:path";


const fixtureBinary = process.env.PVD_SYNTHETIC_FIXTURE_BINARY;
assert.ok(fixtureBinary, "synthetic fixture binary path is required");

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


try {
 const f=await waitForFixture(fixtureProcess);
 assert.match(f.url,/^https:\/\/127\.0\.0\.1:\d+$/);
 const auth=await fixtureLogin(f,f.credential_id,f.password);
 const ro=await fixtureLogin(f,f.read_only_credential_id,f.read_only_password);
 const before=await fixtureRequest(f,"/api/catalog",auth);
 const category=before.json.categories.find(c=>c.active);
 const create=(name)=>({operation:"product.create",idempotency_key:crypto.randomUUID(),name,category_id:category.id,currency_code:"MXN",currency_scale:2});
 const bad=[create("Precio omitido sintético"),{...create("Precio nulo sintético"),price_minor:null},{...create("Precio vacío sintético"),price_minor:""}];
 const send=(body,session=auth)=>fixtureRequest(f,"/api/catalog/mutations",{...session,method:"POST",body});
 const responses=[];
 for(const cmd of bad)responses.push(await send(cmd));
 const catalog=await fixtureRequest(f,"/api/catalog",auth);
 const reconcile=await fixtureRequest(f,"/api/catalog/reconcile",{...auth,method:"POST",body:bad[0]});
 console.log("missing_price="+responses[0].status+" null_price="+responses[1].status+" empty_price="+responses[2].status+" catalog_rows_added="+(catalog.json.products.length-before.json.products.length)+" missing_intent_confirmed="+reconcile.json.confirmed);
 if(responses[0].status===200){
  const open=await fixtureRequest(f,"/api/orders/mutations",{...auth,method:"POST",body:{operation:"account.open",idempotency_key:crypto.randomUUID()}});
  const add=await fixtureRequest(f,"/api/orders/mutations",{...auth,method:"POST",body:{operation:"order.draft_line.add",idempotency_key:crypto.randomUUID(),account_id:open.json.account.id,expected_account_version:open.json.account.version,product_id:responses[0].json.id,expected_product_version:responses[0].json.version,quantity:"2",selections:[]}});
  console.log("omitted_price_line="+add.status+" total_minor="+add.json.total_minor);
 }
 for(const response of responses){assert.equal(response.status,400);assert.equal(response.headers["x-pvd-catalog-rejected"],"1")}
 assert.deepEqual(catalog.json.products,before.json.products);
 assert.equal(reconcile.json.confirmed,false);
 const denied=await send(bad[0],ro);assert.equal(denied.status,403);
 const validCommand={...create("Artículo gratuito explícito"),price_minor:"0"};
 const valid=await send(validCommand);assert.equal(valid.status,200);assert.equal(valid.json.price,"0.00");
 const replay=await send(validCommand);assert.deepEqual(replay.json,valid.json);
 const open=await fixtureRequest(f,"/api/orders/mutations",{...auth,method:"POST",body:{operation:"account.open",idempotency_key:crypto.randomUUID()}});
 const add=await fixtureRequest(f,"/api/orders/mutations",{...auth,method:"POST",body:{operation:"order.draft_line.add",idempotency_key:crypto.randomUUID(),account_id:open.json.account.id,expected_account_version:open.json.account.version,product_id:valid.json.id,expected_product_version:valid.json.version,quantity:"2",selections:[]}});
 assert.equal(add.status,200);assert.equal(add.json.total_minor,"0");
 console.log("readonly="+denied.status+" explicit_zero="+valid.status+" replay="+replay.status+" order_add="+add.status+" total_minor="+add.json.total_minor);
 console.log("PASS actual trusted HTTPS explicit initial price");
} finally {fixtureProcess.kill("SIGINT");await new Promise(resolve=>fixtureProcess.once("exit",resolve));}
