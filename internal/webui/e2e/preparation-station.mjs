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
const child = spawn(binary, [], { stdio: ["pipe", "pipe", "pipe"] });
let browserContext, profile;
let fixtureError = "";
child.stderr.on("data", chunk => { fixtureError += chunk.toString(); });
function ready() { return new Promise((resolve, reject) => { let data=""; child.stdout.on("data", chunk => { data+=chunk.toString(); const n=data.indexOf("\n"); if(n>=0){try{resolve(JSON.parse(data.slice(0,n)))}catch{reject(new Error("invalid fixture readiness"))}} }); child.once("error",reject); child.once("exit",code=>reject(new Error(`fixture exited before readiness (${code})`))); }); }
function command(name) { const before=fixtureError.length; child.stdin.write(name+"\n"); return new Promise((resolve,reject)=>{ const deadline=Date.now()+12000; const poll=()=>{ const next=fixtureError.slice(before); const match=next.match(/fixture:[^\r\n]+/); if(match){ if(match[0].endsWith("failed")) reject(new Error(match[0])); else resolve(match[0]); return } if(Date.now()>deadline) reject(new Error(`fixture command timed out: ${name}`)); else setTimeout(poll,20) }; poll(); }); }
function request(fixture, endpoint, { method="GET",cookie,csrf,body }={}) { return new Promise((resolve,reject)=>{ const url=new URL(endpoint,fixture.url); const headers={Origin:url.origin,"Cache-Control":"no-store"}; if(cookie)headers.Cookie=cookie;if(csrf)headers["X-CSRF-Token"]=csrf;const payload=body===undefined?undefined:JSON.stringify(body);if(payload){headers["Content-Type"]="application/json";headers["Content-Length"]=Buffer.byteLength(payload)} const req=https.request(url,{method,headers,ca:readFileSync(fixture.root_certificate_path),rejectUnauthorized:true},res=>{const chunks=[];res.on("data",c=>chunks.push(c));res.on("end",()=>resolve({status:res.statusCode,headers:res.headers,body:Buffer.concat(chunks).toString()}))});req.on("error",reject);req.end(payload) }); }
async function login(fixture, credentialID, password) { const bootstrap=await request(fixture,"/api/csrf"); const csrf=JSON.parse(bootstrap.body).csrf_token; const response=await request(fixture,"/api/login",{method:"POST",csrf,body:{credential_id:credentialID,password}}); assert.equal(response.status,200);return {cookie:response.headers["set-cookie"].find(x=>x.startsWith("__Host-pvd_session=")).split(";",1)[0],csrf:JSON.parse(response.body).csrf_token}; }
async function pendingPreparation(page, taskID) {
 return page.evaluate(id=>new Promise((resolve,reject)=>{
  const open=indexedDB.open("punto-de-venta-synthetic-pending-v1");
  open.onerror=()=>reject(open.error);
  open.onsuccess=()=>{const db=open.result;const tx=db.transaction("commands","readonly");const get=tx.objectStore("commands").get(`preparation:${id}`);get.onsuccess=()=>resolve(get.result??null);get.onerror=()=>reject(get.error);tx.oncomplete=()=>db.close();tx.onerror=()=>{db.close();reject(tx.error)};};
 }),taskID);
}
function samePending(actual, expected, message) {
 assert.ok(actual,message);assert.equal(actual.actor_id,expected.actor_id,message);assert.equal(actual.installation_id,expected.installation_id,message);assert.deepEqual(actual.body,expected.body,message);
}
async function taskState(fixture, stationID, session, taskID, lane="active") {
 const response=await request(fixture,`/api/preparation/queue?station_id=${encodeURIComponent(stationID)}&lane=${encodeURIComponent(lane)}`,session);assert.equal(response.status,200);
 return JSON.parse(response.body).tasks.find(task=>task.task_id===taskID)??null;
}
try {
 const fixture=await ready(); await command("seed-preparation-workspace");
 profile=mkdtempSync(path.join(os.tmpdir(),"pvd-prep-firefox-"));execFileSync("certutil",["-N","-d",`sql:${profile}`,"--empty-password"],{stdio:"ignore"});execFileSync("certutil",["-A","-d",`sql:${profile}`,"-n","PVD synthetic CA","-t","C,,","-i",fixture.root_certificate_path],{stdio:"ignore"});
 browserContext=await firefox.launchPersistentContext(profile,{headless:true,ignoreHTTPSErrors:false,viewport:{width:1440,height:900},firefoxUserPrefs:{"signon.rememberSignons":false,"signon.autofillForms":false}});const page=browserContext.pages()[0]??await browserContext.newPage();
 let observedWritesDuringRefresh=0;page.on("request",request=>{if(request.method()==="POST"&&new URL(request.url()).pathname==="/api/orders/mutations")observedWritesDuringRefresh++});
 await page.goto(fixture.url);await page.getByLabel("Identificador de acceso").fill(fixture.read_only_credential_id);await page.getByLabel("Contraseña").fill(fixture.read_only_password);await page.getByRole("button",{name:"Iniciar sesión"}).click();
 await page.getByRole("button",{name:"Estación de preparación"}).waitFor({timeout:12000});assert.equal(await page.getByRole("heading",{name:/Agua|Café|Té|producto/i}).count(),0,"station-only session must not see catalog products");await page.getByRole("button",{name:"Estación de preparación"}).click();await page.locator("#prep-title").waitFor();await page.getByText("No hay tareas en esta lista.").waitFor({timeout:10000});
	const stationOnly=await login(fixture,fixture.read_only_credential_id,fixture.read_only_password);const sessionStatus=await request(fixture,"/api/session",stationOnly);assert.equal(sessionStatus.status,200);const stationPermissions=JSON.parse(sessionStatus.body).permissions;assert.ok(stationPermissions.includes("orders.preparation.read")&&stationPermissions.includes("orders.preparation.work"));assert.equal(stationPermissions.includes("catalog.read"),false);assert.equal((await request(fixture,"/api/catalog",stationOnly)).status,403,"station-only identity cannot call the catalog API");let owner=await login(fixture,fixture.credential_id,fixture.password);const stations=await request(fixture,"/api/preparation/stations",owner);assert.equal(stations.status,200);const stationRows=JSON.parse(stations.body).stations;const cocina=stationRows.find(x=>x.code==="cocina"),bar=stationRows.find(x=>x.code==="bar"),meseros=stationRows.find(x=>x.code==="meseros");assert.ok(cocina&&bar&&meseros);assert.equal((await request(fixture,`/api/preparation/queue?station_id=${encodeURIComponent(meseros.id)}`,stationOnly)).status,404,"station-only identity cannot discover another station by ID");
 let listFail=true;await page.route("**/api/preparation/stations",async route=>{if(listFail){listFail=false;await route.fulfill({status:503,contentType:"application/json",body:"{}"})}else await route.continue()});await page.getByRole("button",{name:"Actualizar tablero"}).click();await page.getByRole("button",{name:"Actualizar tablero"}).waitFor({state:"visible"});await page.waitForFunction(()=>!document.querySelector('button[disabled]')?.textContent?.includes('Actualizar tablero'));assert.equal(await page.getByRole("button",{name:"Actualizar tablero"}).isDisabled(),false,"station list failure must release busy state");await page.getByRole("button",{name:"Actualizar tablero"}).click();await page.getByText("No hay tareas en esta lista.").waitFor();
 await page.locator("#prep-station").selectOption(bar.id);await page.getByText("No hay tareas en esta lista.").waitFor();let queueFail=true;await page.route("**/api/preparation/queue*",async route=>{if(queueFail){queueFail=false;await route.fulfill({status:503,contentType:"application/json",body:"{}"})}else await route.continue()});await page.locator("#prep-station").selectOption(cocina.id);await page.getByRole("button",{name:"Actualizar tablero"}).waitFor();assert.equal(await page.locator("#prep-station").inputValue(),cocina.id);await page.getByRole("button",{name:"Actualizar tablero"}).click();await page.getByText("No hay tareas en esta lista.").waitFor();
 assert.equal(observedWritesDuringRefresh,0,"observer/list/queue refresh failures must not write mutations");
 const denied=await request(fixture,"/api/preparation/queue?station_id=00000000000000000000000000000000",owner);assert.ok(denied.status===404||denied.status===403);const before=await request(fixture,`/api/preparation/queue?station_id=${encodeURIComponent(cocina.id)}`,owner);assert.equal(JSON.parse(before.body).tasks.length,0,"producer starts from an empty board");
 await command("confirm-preparation-order");await command("confirm-preparation-order-replay");await command("verify-preparation-producer");await page.getByRole("button",{name:"Actualizar tablero"}).click();await page.getByText("Sin cebolla").first().waitFor({timeout:12000});assert.equal(await page.locator(".prep-card").count(),2,"confirmation producer creates one routed card per distinct confirmed account");const card=page.locator(".prep-card").first();assert.match(await card.innerText(),/Sin cebolla/);assert.equal(await page.locator(".prep-card").evaluateAll(cards=>cards.some(c=>/\$|MXN|total|precio/i.test(c.innerText))),false,"station projection must not disclose price");
 await page.screenshot({path:path.join(screenshots,"preparation-station-desktop.png"),fullPage:true});await page.setViewportSize({width:390,height:844});assert.equal(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),true);await page.screenshot({path:path.join(screenshots,"preparation-station-mobile.png"),fullPage:true});
	const firstQueue=JSON.parse((await request(fixture,`/api/preparation/queue?station_id=${encodeURIComponent(cocina.id)}`,owner)).body).tasks;
	const taskID=firstQueue[0].task_id;
	await page.evaluate(()=>{
		const original=window.fetch.bind(window);let held=false;window.__queueBodyRecords=[];window.__oldQueueRelease=null;
		window.fetch=async(...args)=>{const response=await original(...args);if(String(args[0]).includes('/api/preparation/queue')){
			const record={headersReceived:true,bodyConsumed:false,state:null,version:null};window.__queueBodyRecords.push(record);const json=response.json.bind(response);
			response.json=async()=>{if(!held){held=true;window.__oldQueueRelease=null;await new Promise(resolve=>window.__oldQueueRelease=resolve)}const body=await json();record.bodyConsumed=true;const task=body.tasks.find(item=>item.task_id===window.__staleQueueTaskID);record.state=task?.state??null;record.version=task?.version??null;return body};
		}return response};window.__staleQueueTaskID=null;
	});
	await page.evaluate(id=>window.__staleQueueTaskID=id,taskID);
	await page.getByRole("button",{name:"Actualizar tablero"}).click();
	await page.waitForFunction(()=>window.__queueBodyRecords.length===1&&window.__queueBodyRecords[0].headersReceived&&typeof window.__oldQueueRelease==="function");
	const action={operation:"preparation.task.transition",idempotency_key:"browser-station-owner-accept",task_id:taskID,expected_task_version:"1",next_state:"in_progress"};
	const committed=await request(fixture,"/api/orders/mutations",{...owner,method:"POST",body:action});assert.equal(committed.status,200);const replay=await request(fixture,"/api/orders/mutations",{...owner,method:"POST",body:action});assert.equal(replay.status,200);
	const freshBody=page.waitForFunction(()=>window.__queueBodyRecords.some(record=>record.bodyConsumed&&record.state==="in_progress"&&record.version==="2"));
	await page.getByRole("button",{name:"Actualizar tablero"}).click();await freshBody;
	const taskCard=page.locator(`.prep-card[data-task-id="${taskID}"]`);await page.waitForFunction(id=>document.querySelector(`.prep-card[data-task-id="${id}"]`)?.getAttribute("data-task-version")==="2",taskID);
	await page.evaluate(()=>window.__oldQueueRelease());await page.waitForFunction(()=>window.__queueBodyRecords[0].bodyConsumed);
	await page.evaluate(()=>new Promise(resolve=>requestAnimationFrame(()=>requestAnimationFrame(resolve))));
	assert.equal(await taskCard.getAttribute("data-task-version"),"2","releasing the earlier parsed body cannot restore the stale task version");
	await taskCard.getByText("En preparación",{exact:true}).waitFor();

	// A separate card proves that a failed/uncertain command does not block other work.
	const otherTaskID=firstQueue.find(task=>task.task_id!==taskID).task_id;let abortedBody="";
	await page.route("**/api/orders/mutations",async route=>{abortedBody=route.request().postData()??"";await route.abort()});
	await page.locator(`.prep-card[data-task-id="${otherTaskID}"]`).getByRole("button",{name:"Aceptar preparación"}).click();
	await page.locator(`.prep-card[data-task-id="${otherTaskID}"]`).getByText(/No pudimos confirmar si el cambio se guardó/i).waitFor();await page.unrouteAll();
	const pendingBefore=await pendingPreparation(page,otherTaskID);assert.ok(pendingBefore?.body.idempotency_key);assert.ok(abortedBody);assert.deepEqual(JSON.parse(abortedBody),pendingBefore.body);
	await taskCard.getByRole("button",{name:"Marcar preparada"}).click();await taskCard.waitFor({state:"detached"});assert.equal(await page.getByRole("button",{name:"Activas"}).getAttribute("aria-pressed"),"true","preparing a task keeps the active lane selected");await page.locator(`.prep-card[data-task-id="${otherTaskID}"]`).waitFor();samePending(await pendingPreparation(page,otherTaskID),pendingBefore,"uncertain in-progress task remains visible after selecting the active lane");
	let reconcile503=true;await page.route(/\/api\/orders\/reconcile(?:\?.*)?$/,async route=>{if(reconcile503){reconcile503=false;await route.fulfill({status:503,contentType:"application/json",body:"{}"})}else await route.continue()});
	const failedReconcile=page.waitForResponse(response=>new URL(response.url()).pathname==="/api/orders/reconcile"&&response.request().method()==="POST");
	await page.locator(`.prep-card[data-task-id="${otherTaskID}"]`).getByRole("button",{name:"Consultar resultado"}).click();
	const reconcileResponse=await failedReconcile;assert.equal(reconcileResponse.status(),503,"the injected transient failure must reach the read-only reconciliation request");
	try { await page.getByText(/No se pudo consultar el resultado/i).waitFor({timeout:5000}); }
	catch { console.log("PHASE reconcile-503-ui",JSON.stringify({body:(await page.locator("body").innerText()).slice(-1800),task_id:otherTaskID,pending:await pendingPreparation(page,otherTaskID)}));throw new Error("transient 503 reconciliation was not explained in the station UI"); }
	samePending(await pendingPreparation(page,otherTaskID),pendingBefore,"503 reconciliation preserves exact pending task intent");
	await page.reload();await page.getByRole("button",{name:"Estación de preparación"}).click();await page.getByRole("button",{name:"Actualizar tablero"}).click();await page.locator("#prep-station").selectOption(cocina.id);await page.getByRole("button",{name:"Activas"}).click();assert.equal(await page.locator("#prep-station").inputValue(),cocina.id,"operator explicitly reselects the original station after refreshed station list");await page.locator(`.prep-card[data-task-id="${otherTaskID}"]`).waitFor();samePending(await pendingPreparation(page,otherTaskID),pendingBefore,"reload keeps exact pending intent on the active lane");await page.locator(`.prep-card[data-task-id="${otherTaskID}"]`).getByRole("button",{name:"Consultar resultado"}).waitFor();samePending(await pendingPreparation(page,otherTaskID),pendingBefore,"reload and explicit queue refresh retain the same task key and body");await page.locator(`.prep-card[data-task-id="${otherTaskID}"]`).getByRole("button",{name:"Consultar resultado"}).click();await page.getByText(/Todavía no encontramos una confirmación/i).waitFor();samePending(await pendingPreparation(page,otherTaskID),pendingBefore,"first confirmed=false remains inconclusive");
	await page.locator(`.prep-card[data-task-id="${otherTaskID}"]`).getByRole("button",{name:"Consultar resultado"}).click();await page.getByText(/Todavía no encontramos una confirmación/i).waitFor();samePending(await pendingPreparation(page,otherTaskID),pendingBefore,"second confirmed=false remains inconclusive");
	let retry503=true;await page.route("**/api/orders/mutations",async route=>{if(retry503){retry503=false;await route.fulfill({status:503,contentType:"application/json",body:"{}"})}else await route.continue()});
	await page.locator(`.prep-card[data-task-id="${otherTaskID}"]`).getByRole("button",{name:"Volver a enviar el mismo cambio"}).click();await page.locator(`.prep-card[data-task-id="${otherTaskID}"]`).getByText(/No pudimos confirmar si el cambio se guardó/i).waitFor();samePending(await pendingPreparation(page,otherTaskID),pendingBefore,"503 retry preserves key/body");
	let retryBody="";await page.route("**/api/orders/mutations",async route=>{retryBody=route.request().postData()??"";await route.continue()});
	await page.locator(`.prep-card[data-task-id="${otherTaskID}"]`).getByRole("button",{name:"Volver a enviar el mismo cambio"}).click();
	const otherCard=page.locator(`.prep-card[data-task-id="${otherTaskID}"]`);await page.waitForFunction(id=>document.querySelector(`.prep-card[data-task-id="${id}"]`)?.getAttribute("data-task-version")==="2",otherTaskID);
	await page.unrouteAll();assert.equal(retryBody,abortedBody,"attended recovery reuses the exact original body and key");

	// A response lost after commit is resolved by a read-only reconciliation.
	// Let Firefox perform the real HTTPS request with its trusted NSS CA, then
	// surface a lost response to the app after the server has committed it.
	await page.evaluate(()=>{const original=window.fetch.bind(window);window.__restorePreparationFetch=()=>{window.fetch=original};window.__losePreparationResponse=true;window.__lostPreparationBody="";window.fetch=async(input,init)=>{const body=init?.body??"";const response=await original(input,init);const url=new URL(typeof input==="string"?input:input.url,location.href);if(window.__losePreparationResponse&&url.pathname==="/api/orders/mutations"){window.__losePreparationResponse=false;window.__lostPreparationBody=typeof body==="string"?body:"";throw new TypeError("NetworkError when attempting to fetch resource.")}return response}});
	await otherCard.getByRole("button",{name:"Marcar preparada"}).click();await otherCard.getByText(/No pudimos confirmar si el cambio se guardó/i).waitFor();
	const lostBody=await page.evaluate(()=>window.__lostPreparationBody);await page.evaluate(()=>window.__restorePreparationFetch());
	const preparedPending=await pendingPreparation(page,otherTaskID);assert.ok(preparedPending);assert.ok(lostBody);
	await page.reload();await page.getByRole("button",{name:"Estación de preparación"}).click();await page.getByRole("button",{name:"Actualizar tablero"}).click();await page.locator("#prep-station").selectOption(cocina.id);assert.equal(await page.locator("#prep-station").inputValue(),cocina.id,"operator explicitly returns to the original station after reload");await page.getByRole("button",{name:"Activas"}).waitFor();await page.getByRole("button",{name:/Consultar cambio guardado 1/}).waitFor();console.log("PHASE recovery-discovered",JSON.stringify({lane:"active",status:"prepared",task_id:otherTaskID}));
	let reconciliationMutationPosts=0;await page.evaluate(()=>{const original=window.fetch.bind(window);window.__restoreRecoveryObserver=()=>{window.fetch=original};window.fetch=(input,init)=>{const url=new URL(typeof input==="string"?input:input.url,location.href);if(url.pathname==="/api/orders/mutations"&&init?.method==="POST")window.__recoveryMutationPosts=(window.__recoveryMutationPosts??0)+1;return original(input,init)}});await page.getByRole("button",{name:/Consultar cambio guardado 1/}).click();await page.getByText("El cambio se guardó.").waitFor({timeout:12000});reconciliationMutationPosts=await page.evaluate(()=>window.__recoveryMutationPosts??0);assert.equal(reconciliationMutationPosts,0,"off-page read-only reconciliation does not send a mutation POST");console.log("PHASE recovery-confirmed",JSON.stringify({lane:"active",status:"prepared",task_id:otherTaskID,mutation_posts:reconciliationMutationPosts}));await page.evaluate(()=>window.__restoreRecoveryObserver());
	assert.equal(await pendingPreparation(page,otherTaskID),null,"confirmed result clears only the matching durable intent");await command("verify-preparation-transitions");assert.ok(lostBody);
	await page.setViewportSize({width:1440,height:900});
	await page.screenshot({path:path.join(screenshots,"preparation-station-recovered-desktop.png"),fullPage:true});
	await page.setViewportSize({width:390,height:844});assert.equal(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),true);await page.screenshot({path:path.join(screenshots,"preparation-station-recovered-mobile.png"),fullPage:true});await page.setViewportSize({width:1440,height:900});

	// Create two more tasks for conflict and access-revocation cases.
	await command("confirm-preparation-order-extra-1");await command("confirm-preparation-order-extra-2");await command("verify-preparation-expanded-producer");
	await page.getByRole("button",{name:"Activas"}).click();await page.getByRole("button",{name:"Actualizar tablero"}).click();await page.getByText("Sin cebolla").first().waitFor();
	const expanded=JSON.parse((await request(fixture,`/api/preparation/queue?station_id=${encodeURIComponent(cocina.id)}`,owner)).body).tasks;
	const conflictTask=expanded.find(task=>task.task_id!==taskID&&task.task_id!==otherTaskID&&task.state==="pending");
	const accessTask=expanded.find(task=>task.task_id!==taskID&&task.task_id!==otherTaskID&&task.task_id!==conflictTask.task_id&&task.state==="pending");assert.ok(conflictTask&&accessTask);
	const conflictAction={operation:"preparation.task.transition",idempotency_key:"browser-station-conflict-peer",task_id:conflictTask.task_id,expected_task_version:"1",next_state:"in_progress"};
	assert.equal((await request(fixture,"/api/orders/mutations",{...owner,method:"POST",body:conflictAction})).status,200);
	const conflictCard=page.locator(`.prep-card[data-task-id="${conflictTask.task_id}"]`);
	await conflictCard.getByRole("button",{name:"Aceptar preparación"}).click();
	await conflictCard.getByText(/La tarea se actualizó en otro dispositivo/i).waitFor();
	assert.match(await conflictCard.innerText(),/Este cambio no se aplicó/);
	await page.setViewportSize({width:1440,height:900});
	await page.screenshot({path:path.join(screenshots,"preparation-station-conflict-desktop.png"),fullPage:true});
	await page.setViewportSize({width:390,height:844});assert.equal(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),true);await page.screenshot({path:path.join(screenshots,"preparation-station-conflict-mobile.png"),fullPage:true});await page.setViewportSize({width:1440,height:900});
	await page.locator(`.prep-card[data-task-id="${conflictTask.task_id}"]`).getByRole("button",{name:"Revisar tarea actualizada"}).click();await page.getByText(/Revisa la tarea actual antes de continuar/i).waitFor();

	// Session expiry returns 401: hide the board and keep the exact pending change.
	let expiredRequestBody="";await page.route("**/api/orders/mutations",async route=>{expiredRequestBody=route.request().postData()??"";await route.abort()});
	await page.locator(`.prep-card[data-task-id="${accessTask.task_id}"]`).getByRole("button",{name:"Aceptar preparación"}).click();await page.locator(`.prep-card[data-task-id="${accessTask.task_id}"]`).getByText(/No pudimos confirmar si el cambio se guardó/i).waitFor();await page.unrouteAll();
	const expiredPending=await pendingPreparation(page,accessTask.task_id);assert.ok(expiredPending);await command("expire");
	let denied401Body="";await page.route("**/api/orders/mutations",async route=>{denied401Body=route.request().postData()??"";await route.continue()});
	const denied401Response=page.waitForResponse(response=>new URL(response.url()).pathname==="/api/orders/mutations"&&response.request().method()==="POST");
	await page.locator(`.prep-card[data-task-id="${accessTask.task_id}"]`).getByRole("button",{name:"Volver a enviar el mismo cambio"}).click();
	assert.equal((await denied401Response).status(),401,"expired session must reject the retry before idempotency replay");
	await page.getByRole("alert").filter({hasText:"La sesión caducó"}).waitFor();samePending(await pendingPreparation(page,accessTask.task_id),expiredPending,"401 hides protected station and retains original key/body");
	assert.equal(await page.locator(".prep-card").count(),0);assert.equal(await page.locator("#prep-station").count(),0);await page.unrouteAll();assert.equal(denied401Body,JSON.stringify(expiredPending.body));
	owner=await login(fixture,fixture.credential_id,fixture.password);assert.deepEqual(await taskState(fixture,cocina.id,owner,accessTask.task_id),{...accessTask,state:"pending",version:"1"},"401 retry has no transition effect");
	await page.reload();await page.getByLabel("Identificador de acceso").fill(fixture.read_only_credential_id);await page.getByLabel("Contraseña").fill(fixture.read_only_password);await page.getByRole("button",{name:"Iniciar sesión"}).click();await page.getByRole("button",{name:"Estación de preparación"}).waitFor();await page.getByRole("button",{name:"Estación de preparación"}).click();await page.getByRole("button",{name:"Actualizar tablero"}).click();await page.locator("#prep-station").selectOption(cocina.id);await page.getByRole("button",{name:"Activas"}).click();assert.equal(await page.locator("#prep-station").inputValue(),cocina.id,"operator explicitly returns to kitchen after session re-login");assert.equal(await page.getByRole("button",{name:/Consultar cambio guardado 1/}).count(),0,"another actor cannot discover the prior actor pending intent");samePending(await pendingPreparation(page,accessTask.task_id),expiredPending,"session re-login retains exact pending task intent");
	await page.locator(`.prep-card[data-task-id="${accessTask.task_id}"]`).waitFor();await page.locator(`.prep-card[data-task-id="${accessTask.task_id}"]`).getByRole("button",{name:"Consultar resultado"}).waitFor();
	await page.locator(`.prep-card[data-task-id="${accessTask.task_id}"]`).getByRole("button",{name:"Consultar resultado"}).click();await page.getByText(/Todavía no encontramos una confirmación/i).waitFor();samePending(await pendingPreparation(page,accessTask.task_id),expiredPending,"post-login reconciliation leaves uncommitted intent intact");
	let authorizedBody="";await page.route("**/api/orders/mutations",async route=>{authorizedBody=route.request().postData()??"";await route.continue()});
	await page.locator(`.prep-card[data-task-id="${accessTask.task_id}"]`).getByRole("button",{name:"Volver a enviar el mismo cambio"}).click();
	await page.waitForFunction(id=>document.querySelector(`.prep-card[data-task-id="${id}"]`)?.getAttribute("data-task-version")==="2",accessTask.task_id);await page.unrouteAll();assert.equal(authorizedBody,expiredRequestBody,"re-login recovery reuses exact original body");

	// A current work-permission revocation returns 403 and preserves the next exact intent.
	let workDeniedBody="";await page.route("**/api/orders/mutations",async route=>{workDeniedBody=route.request().postData()??"";await route.abort()});
	await page.locator(`.prep-card[data-task-id="${accessTask.task_id}"]`).getByRole("button",{name:"Marcar preparada"}).click();await page.locator(`.prep-card[data-task-id="${accessTask.task_id}"]`).getByText(/No pudimos confirmar si el cambio se guardó/i).waitFor();await page.unrouteAll();
	const workPending=await pendingPreparation(page,accessTask.task_id);await command("revoke-station-only-preparation-work");
	const denied403Response=page.waitForResponse(response=>new URL(response.url()).pathname==="/api/orders/mutations"&&response.request().method()==="POST");
	await page.locator(`.prep-card[data-task-id="${accessTask.task_id}"]`).getByRole("button",{name:"Volver a enviar el mismo cambio"}).click();
	const denied403=await denied403Response;assert.equal(denied403.status(),403,"revoked work permission must reject retry before idempotency replay");
	try { await page.getByRole("alert").filter({hasText:"Ya no puedes acceder a esta estación"}).waitFor({timeout:5000}); }
	catch { console.log("PHASE revoked-retry-ui",JSON.stringify({status:denied403.status(),body:(await page.locator("body").innerText()).slice(-1800),task_id:accessTask.task_id,pending:await pendingPreparation(page,accessTask.task_id)}));throw new Error("revoked retry did not hide station data with an access message"); }
	samePending(await pendingPreparation(page,accessTask.task_id),workPending,"403 hides station and retains exact pending key/body");assert.equal(await page.locator(".prep-card").count(),0);assert.equal(await page.locator("#prep-station").count(),0);assert.ok(workDeniedBody);assert.deepEqual(await taskState(fixture,cocina.id,owner,accessTask.task_id),{...accessTask,state:"in_progress",version:"2"},"403 retry has no transition effect");
	await command("restore-station-only-preparation-work");await page.reload();await page.getByRole("button",{name:"Estación de preparación"}).waitFor();await page.getByRole("button",{name:"Estación de preparación"}).click();await page.getByRole("button",{name:"Actualizar tablero"}).click();await page.locator("#prep-station").selectOption(cocina.id);await page.getByRole("button",{name:"Activas"}).click();assert.equal(await page.locator("#prep-station").inputValue(),cocina.id,"operator explicitly returns to kitchen after permission restoration");samePending(await pendingPreparation(page,accessTask.task_id),workPending,"reload after permission restoration retains exact pending intent");
	await page.locator(`.prep-card[data-task-id="${accessTask.task_id}"]`).getByRole("button",{name:"Consultar resultado"}).waitFor();
	// Membership revoked after the UI shows the pending action: 404 on reconciliation.
	let revokedForReconcile=false;await page.route(/\/api\/orders\/reconcile(?:\?.*)?$/,async route=>{if(!revokedForReconcile){revokedForReconcile=true;await command("revoke-station-only-cocina-membership")}await route.continue()});
	const denied404Response=page.waitForResponse(response=>new URL(response.url()).pathname==="/api/orders/reconcile"&&response.request().method()==="POST");
	await page.locator(`.prep-card[data-task-id="${accessTask.task_id}"]`).getByRole("button",{name:"Consultar resultado"}).click();const denied404=await denied404Response;assert.equal(denied404.status(),404,"revoked station membership must hide reconciliation result");await page.getByRole("alert").filter({hasText:"Ya no puedes acceder a esta estación"}).waitFor();
	samePending(await pendingPreparation(page,accessTask.task_id),workPending,"404 reconciliation hides station and retains exact pending key/body");assert.equal(await page.locator(".prep-card").count(),0);assert.equal(await page.locator("#prep-station").count(),0);assert.deepEqual(await taskState(fixture,cocina.id,owner,accessTask.task_id),{...accessTask,state:"in_progress",version:"2"},"404 reconciliation is read-only");await page.unrouteAll();

	// Station list succeeds, then membership is revoked before its queue response.
	await command("restore-station-only-cocina-membership");await page.getByRole("button",{name:"Actualizar tablero"}).click();await page.locator("#prep-station").waitFor();await page.locator("#prep-station").selectOption(cocina.id);assert.equal(await page.locator("#prep-station").inputValue(),cocina.id,"operator explicitly returns to kitchen before the between-list-and-queue revocation test");let revokeBeforeQueue=false;
	await page.route("**/api/preparation/queue*",async route=>{if(!revokeBeforeQueue){revokeBeforeQueue=true;await command("revoke-station-only-cocina-membership")}await route.continue()});
	const deniedQueueResponse=page.waitForResponse(response=>new URL(response.url()).pathname==="/api/preparation/queue");
	await page.getByRole("button",{name:"Actualizar tablero"}).click();await page.getByRole("alert").filter({hasText:"Ya no puedes acceder a esta estación"}).waitFor();const queueDenial=await deniedQueueResponse;assert.ok([403,404].includes(queueDenial.status()),`revoked station membership must reject the queue request (got ${queueDenial.status()})`);
	samePending(await pendingPreparation(page,accessTask.task_id),workPending,"queue membership denial hides station labels and preserves exact pending intent");assert.equal(await page.locator(".prep-card").count(),0);assert.equal(await page.locator("#prep-station").count(),0);await page.unrouteAll();

	// Restore membership, review/retry the same authorized operation, and preserve the strict terminal state.
	await command("restore-station-only-cocina-membership");await page.getByRole("button",{name:"Actualizar tablero"}).click();await page.locator("#prep-station").selectOption(cocina.id);assert.equal(await page.locator("#prep-station").inputValue(),cocina.id,"operator explicitly returns to kitchen after membership restoration");
	await page.locator(`.prep-card[data-task-id="${accessTask.task_id}"]`).getByRole("button",{name:"Volver a enviar el mismo cambio"}).waitFor();
	let recoveredBody="";await page.route("**/api/orders/mutations",async route=>{recoveredBody=route.request().postData()??"";await route.continue()});
	await page.locator(`.prep-card[data-task-id="${accessTask.task_id}"]`).getByRole("button",{name:"Volver a enviar el mismo cambio"}).click();
	await page.locator(`.prep-card[data-task-id="${accessTask.task_id}"]`).waitFor({state:"detached"});await page.unrouteAll();assert.equal(recoveredBody,JSON.stringify(workPending.body));assert.equal(await pendingPreparation(page,accessTask.task_id),null);assert.equal(await page.getByRole("button",{name:"Activas"}).getAttribute("aria-pressed"),"true","recovering a prepared task keeps the active lane selected");assert.deepEqual(await taskState(fixture,cocina.id,owner,accessTask.task_id,"prepared"),{...accessTask,state:"prepared",version:"3"},"recovered terminal state is durable and not reopened");
	await command("verify-preparation-final-counts");
	await page.screenshot({path:path.join(screenshots,"preparation-station-revocation-recovery-desktop.png"),fullPage:true});

	// Exercise more than one bounded page through real ConfirmDraft and station transitions.
	await command("seed-preparation-pagination");
	const firstProgress=JSON.parse((await request(fixture,`/api/preparation/queue?station_id=${encodeURIComponent(cocina.id)}&lane=in_progress`,owner)).body);
	assert.equal(firstProgress.tasks.length,50);assert.ok(firstProgress.in_progress_count>50&&firstProgress.has_more,"fixture must exceed one accepted-task page");
	const secondProgress=JSON.parse((await request(fixture,`/api/preparation/queue?station_id=${encodeURIComponent(cocina.id)}&lane=in_progress&cursor=${encodeURIComponent(firstProgress.next_cursor)}`,owner)).body);
	assert.ok(secondProgress.tasks.length>0);const offscreenTask=secondProgress.tasks[0];
	await page.getByRole("button",{name:/En preparación/}).click();await page.getByText(/Página 1 · 50 de/).waitFor();
	assert.equal(await page.locator(".prep-card").count(),50,"first bounded page contains only fifty tasks");
	await page.screenshot({path:path.join(screenshots,"preparation-station-pagination-desktop.png"),fullPage:true});
	await page.setViewportSize({width:390,height:844});assert.equal(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),true);await page.screenshot({path:path.join(screenshots,"preparation-station-pagination-mobile.png"),fullPage:true});await page.setViewportSize({width:1440,height:900});
	await page.getByRole("button",{name:"Más tareas"}).click();await page.locator(`.prep-card[data-task-id="${offscreenTask.task_id}"]`).waitFor();
	await page.getByRole("button",{name:"Página anterior"}).click();await page.getByText(/Página 1 · 50 de/).waitFor();assert.equal(await page.locator(`.prep-card[data-task-id="${offscreenTask.task_id}"]`).count(),0,"previous page returns to the same first bounded slice");
	await page.getByRole("button",{name:"Más tareas"}).click();await page.locator(`.prep-card[data-task-id="${offscreenTask.task_id}"]`).waitFor();
	let pageTaskPostCount=0;let queueFailureArmed=false;let queueFailureUsed=false;
	await page.route("**/api/orders/mutations",async route=>{const body=route.request().postDataJSON();if(body?.task_id===offscreenTask.task_id&&body?.next_state==="prepared"){pageTaskPostCount++;queueFailureArmed=true}await route.continue()});
	await page.route("**/api/preparation/queue*",async route=>{if(queueFailureArmed&&!queueFailureUsed){queueFailureUsed=true;await route.fulfill({status:503,contentType:"application/json",body:"{}"})}else await route.continue()});
	const pageTaskCommit=page.waitForResponse(response=>new URL(response.url()).pathname==="/api/orders/mutations"&&response.request().method()==="POST"&&response.status()===200);
	await page.locator(`.prep-card[data-task-id="${offscreenTask.task_id}"]`).getByRole("button",{name:"Marcar preparada"}).click();await pageTaskCommit;
	await page.getByRole("alert").getByText("El cambio se guardó, pero no pudimos actualizar el tablero. Actualiza el tablero para ver los datos.").waitFor();
	assert.equal(pageTaskPostCount,1,"confirmed action is sent once even when the following queue read fails");assert.equal(await page.locator(".prep-notice").count(),0,"queue failure must not announce a successful refresh");assert.equal(await pendingPreparation(page,offscreenTask.task_id),null,"confirmed action clears only its exact pending intent");
	assert.deepEqual(await taskState(fixture,cocina.id,owner,offscreenTask.task_id,"prepared"),{...offscreenTask,state:"prepared",version:"3"},"the service committed the one transition despite a transient read failure");
	await page.screenshot({path:path.join(screenshots,"preparation-station-refresh-recovery-desktop.png"),fullPage:true});
	await page.getByRole("button",{name:"Actualizar tablero"}).click();await page.getByText(/Página 1 · 50 de/).waitFor();assert.equal(await page.locator(`.prep-card[data-task-id="${offscreenTask.task_id}"]`).count(),0,"refresh preserves the explicitly selected in-progress lane and does not leave a prepared task there");assert.equal(await page.getByRole("button",{name:"En preparación"}).getAttribute("aria-pressed"),"true");assert.deepEqual(await taskState(fixture,cocina.id,owner,offscreenTask.task_id,"prepared"),{...offscreenTask,state:"prepared",version:"3"},"prepared task remains available in its own lane after refresh");
	await page.screenshot({path:path.join(screenshots,"preparation-station-refresh-recovered-desktop.png"),fullPage:true});
	await page.setViewportSize({width:390,height:844});assert.equal(await page.evaluate(()=>document.documentElement.scrollWidth<=innerWidth),true);await page.screenshot({path:path.join(screenshots,"preparation-station-refresh-recovered-mobile.png"),fullPage:true});await page.setViewportSize({width:1440,height:900});
	await page.unrouteAll();

	await command("revoke-station-only-preparation-read");const deniedListResponse=page.waitForResponse(response=>new URL(response.url()).pathname==="/api/preparation/stations"&&response.status()===403);
	await page.getByRole("button",{name:"Actualizar tablero"}).click();await page.getByRole("alert").filter({hasText:"Ya no puedes acceder a esta estación"}).waitFor({timeout:10000});await deniedListResponse;
	assert.equal(await page.locator(".prep-card").count(),0);assert.equal(await page.locator("#prep-station").count(),0);
	console.log("PASS: trusted Firefox (strict CA) station-only identity without catalog; ConfirmDraft modifier snapshot/replay; two refreshes with an explicit headers/body/render barrier; bounded pending/in-progress/prepared lanes; task beyond page one; post-commit queue 503 with exact success/failure copy and one write; 503 recovery; exact-key 401/403/404 denial preservation; queue/list membership revocation; 409 conflict; explicit recovery; desktop/mobile screenshots; no unauthorized task effects.");
} catch(error){console.error(error instanceof Error?error.message:"station Firefox test failed");process.exitCode=1} finally {if(browserContext)await browserContext.close();if(profile)rmSync(profile,{recursive:true,force:true});if(child.exitCode===null&&child.signalCode===null){child.kill("SIGINT");await new Promise(resolve=>child.once("exit",resolve))}}
