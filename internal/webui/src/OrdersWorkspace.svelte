<script lang="ts">
	import { onDestroy } from "svelte";
	import { clearPendingOrder, loadPendingOrder, markPendingOrderConflict, savePendingOrder, type OrdersClientContext, type PendingOrder } from "./pending-orders";

	import { initialSelections, quoteLine, type OrderProduct as Product, type Selection } from "./order-quote";
	type Line = { id: string; product_name: string; quantity: string; unit_price_minor: string; line_total_minor: string; version: string; applied_options: { group_name:string; option_name:string; price_delta_minor:string }[] };
	type Account = { id: string; status: string; version: string; modality: string; table_id?: string; currency_code: string; currency_scale: number };
	type AccountView = { account: Account; draft_lines: Line[]; total_minor: string; confirmed: boolean };
	type Table = { id: string; name: string; status: string; version: string; open_accounts: number };
	type Snapshot = { accounts: AccountView[]; tables: Table[] };
	let { csrf, context, permissions, products, online }: { csrf: string; context: OrdersClientContext | null; permissions: string[]; products: Product[]; online: boolean } = $props();
	const draftPermission = "orders.draft.edit";
	const tableAssignPermission = "orders.table.assign";
	const tableManagePermission = "orders.table.manage";
	const confirmedMovePermission = "orders.confirmed_line.move";
	function permits(operation: unknown): boolean {
		switch (operation) {
			case "account.open": case "account.modality.set":
			case "order.draft_line.add": case "order.draft_line.update":
			case "account.draft.split": case "account.draft.join":
				return permissions.includes(draftPermission);
			case "account.confirmed_lines.move": return permissions.includes(confirmedMovePermission);
			case "account.table.assign": return permissions.includes(tableAssignPermission);
			case "table.create": case "table.rename": case "table.archive":
				return permissions.includes(tableManagePermission);
			default: return false;
		}
	}
	let snapshot = $state<Snapshot>({ accounts: [], tables: [] });
	let selected = $state("");
	let selectedProduct = $state("");
 let quantity = $state("1");
 let selectedVersion = $state("");
 let selections = $state<Selection[]>([]);
 let preparedProduct = $derived(products.find(item=>item.id===selectedProduct && item.active && item.version===selectedVersion));
 let quote = $derived(preparedProduct ? quoteLine(preparedProduct,selections,quantity) : null);
 function chooseProduct(id:string):void {
  const product=products.find(item=>item.id===id&&item.active);
  selectedProduct=id;
  selectedVersion=product?.version??"";
  selections=product?initialSelections(product):[];
 }
 function toggleChoice(groupID:string,optionID:string,checked:boolean,max:number):void {
  selections=selections.map(item=>{
   if(item.group_id!==groupID)return item;
   const next=item.option_ids.filter(id=>id!==optionID);
   if(checked && next.length<max)next.push(optionID);
   return {...item,option_ids:next};
  });
 }
 function choiceChecked(groupID:string,optionID:string):boolean {
  return selections.some(item=>item.group_id===groupID&&item.option_ids.includes(optionID));
 }
 function choiceFull(groupID:string,max:number):boolean {
  return (selections.find(item=>item.group_id===groupID)?.option_ids.length??0)>=max;
 }
	let tableName = $state("");
	let selectedTransferLines = $state<string[]>([]);
	let transferSelectionScope = $state("");
	let selectedConfirmedLines = $state<{ line_id: string; expected_line_version: string }[]>([]);
	let confirmedSelectionScope = $state("");
	let confirmedMoveTargetID = $state("");
	let confirmedMoveTargetScope = $state("");
	let staleConfirmedMoveTargetID = $state("");
	let joinTargetID = $state("");
	let joinTargetScope = $state("");
	let staleJoinTargetID = $state("");
	let message = $state("");
	let error = $state("");
	let busy = $state(false);
	let pending = $state.raw<PendingOrder | null>(null);
	let storageReady = $state(false);
	let blockedIdentity = $state(false);
	let mounted = true;
	let refreshRequested = false;
	let lastSessionKey: string | null = null;
	let selectedView = $derived(snapshot.accounts.find((item) => item.account.id === selected));
	let currentTransferScope = $derived(selectedView ? `${selectedView.account.id}:${selectedView.account.version}` : "");
	let joinTargets = $derived(selectedView && !selectedView.confirmed && !selectedView.account.table_id
		? snapshot.accounts.filter(item => item.account.id !== selectedView.account.id && item.account.status === "open" && !item.confirmed && !item.account.table_id && item.account.modality === selectedView.account.modality && item.account.currency_code === selectedView.account.currency_code && item.account.currency_scale === selectedView.account.currency_scale)
		: []);
	let selectedJoinTarget = $derived(joinTargets.find(item => item.account.id === joinTargetID));
	let currentJoinTargetScope = $derived(selectedJoinTarget ? `${selectedJoinTarget.account.id}:${selectedJoinTarget.account.version}` : "");
	let joinTargetValid = $derived(!!selectedJoinTarget && joinTargetScope === currentJoinTargetScope);
	let staleJoinTarget = $derived(snapshot.accounts.find(item => item.account.id === staleJoinTargetID));
	let transferSelectionValid = $derived(!!selectedView && transferSelectionScope === currentTransferScope && selectedTransferLines.length > 0 && selectedTransferLines.every(id => selectedView.draft_lines.some(line => line.id === id)));
	let currentConfirmedScope = $derived(selectedView?.confirmed ? `${selectedView.account.id}:${selectedView.account.version}` : "");
	let confirmedMoveTargets = $derived(selectedView?.confirmed
		? snapshot.accounts.filter(item => item.account.id !== selectedView.account.id && item.account.status === "confirmed" && item.confirmed && item.account.modality === selectedView.account.modality && item.account.currency_code === selectedView.account.currency_code && item.account.currency_scale === selectedView.account.currency_scale && (item.account.table_id ?? "") === (selectedView.account.table_id ?? ""))
		: []);
	let selectedConfirmedMoveTarget = $derived(confirmedMoveTargets.find(item => item.account.id === confirmedMoveTargetID));
	let currentConfirmedMoveTargetScope = $derived(selectedConfirmedMoveTarget ? `${selectedConfirmedMoveTarget.account.id}:${selectedConfirmedMoveTarget.account.version}` : "");
	let confirmedMoveTargetValid = $derived(!!selectedConfirmedMoveTarget && confirmedMoveTargetScope === currentConfirmedMoveTargetScope);
	let staleConfirmedMoveTarget = $derived(snapshot.accounts.find(item => item.account.id === staleConfirmedMoveTargetID));
	let confirmedSelectionValid = $derived(!!selectedView?.confirmed && confirmedSelectionScope === currentConfirmedScope && selectedConfirmedLines.length > 0 && selectedConfirmedLines.every(item => selectedView.draft_lines.some(line => line.id === item.line_id && line.version === item.expected_line_version)));
	$effect(() => {
		const scope = currentTransferScope;
		if (scope !== transferSelectionScope) {
			selectedTransferLines = [];
			transferSelectionScope = scope;
		}
		if (currentConfirmedScope !== confirmedSelectionScope) {
			selectedConfirmedLines = [];
			confirmedSelectionScope = currentConfirmedScope;
		}
		const confirmedTarget = confirmedMoveTargets.find(item => item.account.id === confirmedMoveTargetID);
		if (confirmedMoveTargetID && (!confirmedTarget || `${confirmedTarget.account.id}:${confirmedTarget.account.version}` !== confirmedMoveTargetScope)) {
			staleConfirmedMoveTargetID = confirmedMoveTargetID;
			confirmedMoveTargetID = "";
			confirmedMoveTargetScope = "";
		}
		const joinTarget = joinTargets.find(item => item.account.id === joinTargetID);
		if (joinTargetID && (!joinTarget || `${joinTarget.account.id}:${joinTarget.account.version}` !== joinTargetScope)) {
			staleJoinTargetID = joinTargetID;
			joinTargetID = "";
			joinTargetScope = "";
		}
	});
	const esc = (value: string) => encodeURIComponent(value);

	type Session = OrdersClientContext & { csrf: string };
	function currentSession(): Session | null {
		return mounted && online && csrf && context
			? { actor_id: context.actor_id, installation_id: context.installation_id, csrf } : null;
	}
	function stillCurrent(session: Session): boolean {
		const now = currentSession();
		return !!now && now.csrf === session.csrf && now.actor_id === session.actor_id && now.installation_id === session.installation_id;
	}
	function owns(entry: PendingOrder, session: Session): boolean {
		return entry.actor_id === session.actor_id && entry.installation_id === session.installation_id;
	}
	async function load(session = currentSession()): Promise<void> {
		if (!session) return;
		try {
			const response = await fetch("/api/orders", { credentials: "same-origin", cache: "no-store", headers: { "X-CSRF-Token": session.csrf }, signal: AbortSignal.timeout(8000) });
			if (!response.ok) throw new Error("No se pudo consultar cuentas y mesas.");
			const body: unknown = await response.json();
			if (!stillCurrent(session)) return;
			if (!body || typeof body !== "object" || !Array.isArray((body as Snapshot).accounts) || !Array.isArray((body as Snapshot).tables)) throw new Error("Respuesta inválida.");
			snapshot = body as Snapshot;
			if (!snapshot.accounts.some(item => item.account.id === selected)) selected = snapshot.accounts[0]?.account.id ?? "";
		} catch (cause) { if (stillCurrent(session)) error = cause instanceof Error ? cause.message : "No se pudo actualizar."; }
	}

	async function readPending(session: Session): Promise<PendingOrder | null> {
		const entry = (await loadPendingOrder()) ?? null;
		if (!stillCurrent(session)) return null;
		pending = entry;
		blockedIdentity = !!entry && !owns(entry, session);
		storageReady = true;
		return entry;
	}

	async function finish(entry: PendingOrder, session: Session, text: string): Promise<void> {
		await clearPendingOrder(entry);
		if (!stillCurrent(session)) return;
		await readPending(session);
		if (!stillCurrent(session)) return;
		message = text;
		await load(session);
	}

	async function discardConflictedPending(): Promise<void> {
		const session = currentSession();
		const entry = pending;
		if (!session || !entry || entry.disposition !== "version_conflict" || !owns(entry, session) || busy) return;
		busy = true;
		try {
			if (await clearPendingOrder(entry)) {
				pending = null;
				await readPending(session);
				error = "La intención rechazada se retiró. Actualiza la cuenta y prepara una operación nueva.";
			}
		} catch (cause) { if (stillCurrent(session)) error = cause instanceof Error ? cause.message : "No se pudo retirar la intención rechazada."; }
		finally { endBusy(); }
	}

	async function reconcile(entry: PendingOrder, session: Session): Promise<boolean> {
		if (!stillCurrent(session) || !owns(entry, session)) return false;
		const response = await fetch("/api/orders/reconcile", { method: "POST", credentials: "same-origin", cache: "no-store", signal: AbortSignal.timeout(8000), headers: { "Content-Type": "application/json", "X-CSRF-Token": session.csrf }, body: JSON.stringify(entry.body) });
		if (!response.ok) return false;
		const result = await response.json() as { confirmed?: boolean };
		if (result.confirmed === true) { await finish(entry, session, "Se recuperó el resultado confirmado."); return true; }
		return false;
	}

	async function dispatch(entry: PendingOrder, session: Session): Promise<void> {
		if (!stillCurrent(session) || !owns(entry, session)) throw new Error("La sesión cambió. Se conserva la intención original.");
		if (!permits(entry.body.operation)) throw new Error("No tienes permiso vigente para recuperar este cambio. La intención se conserva.");
		let response: Response;
		try {
			response = await fetch("/api/orders/mutations", { method: "POST", credentials: "same-origin", cache: "no-store", signal: AbortSignal.timeout(8000), headers: { "Content-Type": "application/json", "X-CSRF-Token": session.csrf }, body: JSON.stringify(entry.body) });
		} catch { throw new Error("No llegó confirmación. La intención quedó guardada para reconciliarla."); }
			if ([400, 404, 409].includes(response.status)) {
			let code = "";
			let rejection = "";
			try {
				const payload = await response.json() as { code?: string; message?: string };
				code = payload.code ?? "";
				rejection = typeof payload.message === "string" ? payload.message : "";
			} catch { /* retain ambiguity */ }
			if (code === "version_conflict") {
				await markPendingOrderConflict(entry);
				if (stillCurrent(session)) await readPending(session);
				throw new Error(rejection || "La versión cambió. La intención original se conserva sin actualizarla; revisa el estado antes de preparar otra.");
			}
			if (["invalid_command", "invalid_quantity", "not_found", "amount_overflow", "currency_mismatch", "choice_required", "invalid_choice", "already_confirmed", "account_joined", "version_exhausted", "insufficient_stock", "inventory_reserved"].includes(code)) {
				await finish(entry, session, "");
				throw new Error(rejection || "El servidor rechazó este intento. Actualiza y prepara uno nuevo.");
			}
		}
		if (!response.ok) throw new Error("El resultado sigue incierto. Se conserva la intención para reconciliarla.");
		await finish(entry, session, "Cambio guardado.");
	}

	async function send(operation: string, fields: Record<string, unknown>): Promise<void> {
		const session = currentSession();
		if (!permits(operation)) { error = "No tienes permiso para realizar este cambio."; return; }
		if (busy || !session || !storageReady) { error = "La sesión, conexión o almacenamiento no está listo."; return; }
		busy = true; error = ""; message = "";
		try {
			// Re-read durable state even if another tab has changed it.
			const existing = await readPending(session);
			if (!stillCurrent(session)) return;
			if (existing) throw new Error("Existe una intención pendiente. Recupérala antes de preparar otro cambio.");
			if (!permits(operation)) throw new Error("No tienes permiso para realizar este cambio.");
			const entry: PendingOrder = { actor_id: session.actor_id, installation_id: session.installation_id, body: { operation, idempotency_key: crypto.randomUUID(), ...fields } };
			if (!await savePendingOrder(entry)) {
				await readPending(session);
				throw new Error("Otra pestaña guardó una intención. Recupérala antes de continuar.");
			}
			if (!stillCurrent(session)) return;
			pending = entry;
			await dispatch(entry, session);
		} catch (cause) { if (stillCurrent(session)) error = cause instanceof Error ? cause.message : "No se pudo completar el cambio."; }
		finally { endBusy(); }
	}

	function endBusy(): void {
		if (!mounted) return;
		busy = false;
		if (refreshRequested) {
			refreshRequested = false;
			queueMicrotask(() => { if (mounted) void recover(); });
		}
	}

	async function recover(retry = false): Promise<void> {
		const session = currentSession();
		if (!session) return;
		if (busy) { refreshRequested = true; return; }
		busy = true; error = "";
		try {
			const entry = await readPending(session);
			if (!stillCurrent(session)) return;
			await load(session);
			if (entry && entry.disposition !== "version_conflict" && owns(entry, session) && permits(entry.body.operation) && !await reconcile(entry, session) && retry && stillCurrent(session)) {
				// Only the explicit recovery action can retry a persisted mutation.
				await dispatch(entry, session);
			}
		} catch (cause) { if (stillCurrent(session)) error = cause instanceof Error ? cause.message : "No se pudo recuperar la intención."; }
		finally { endBusy(); }
	}

	function openAccount(): void { void send("account.open", {}); }
	function selectAccount(id: string): void {
		selected = id;
		selectedTransferLines = [];
		selectedConfirmedLines = [];
		transferSelectionScope = id && snapshot.accounts.find(item => item.account.id === id)
			? `${id}:${snapshot.accounts.find(item => item.account.id === id)!.account.version}` : "";
		joinTargetID = "";
		joinTargetScope = "";
	}
	function setModality(account: Account, modality: string): void { void send("account.modality.set", { account_id: account.id, expected_account_version: account.version, modality }); }
	function assign(account: Account, tableID: string): void { void send("account.table.assign", { account_id: account.id, expected_account_version: account.version, table_id: tableID }); }
	function createTable(): void { if (!permits("table.create")) return; void send("table.create", { name: tableName }); tableName = ""; }
	function toggleTransferLine(id: string, checked: boolean): void {
		if (!selectedView) return;
		transferSelectionScope = currentTransferScope;
		selectedTransferLines = checked ? [...new Set([...selectedTransferLines, id])] : selectedTransferLines.filter(item => item !== id);
	}
	function splitSelected(): void {
		if (!selectedView || !transferSelectionValid) return;
		void send("account.draft.split", { account_id: selectedView.account.id, expected_account_version: selectedView.account.version, line_ids: [...selectedTransferLines] });
		selectedTransferLines = [];
	}
	function joinSelected(): void {
		const target = selectedJoinTarget?.account;
		if (!selectedView || !target || !joinTargetValid) return;
		void send("account.draft.join", { account_id: selectedView.account.id, expected_account_version: selectedView.account.version, destination_account_id: target.id, expected_destination_version: joinTargetScope.slice(target.id.length + 1) });
		joinTargetID = "";
		joinTargetScope = "";
		staleJoinTargetID = "";
		confirmedMoveTargetID = "";
		confirmedMoveTargetScope = "";
		staleConfirmedMoveTargetID = "";
	}
	function chooseJoinTarget(id: string): void {
		staleJoinTargetID = "";
		joinTargetID = id;
		const target = joinTargets.find(item => item.account.id === id)?.account;
		joinTargetScope = target ? `${target.id}:${target.version}` : "";
	}
	function toggleConfirmedLine(line: Line, checked: boolean): void {
		if (!selectedView?.confirmed) return;
		confirmedSelectionScope = currentConfirmedScope;
		selectedConfirmedLines = checked
			? [...selectedConfirmedLines.filter(item => item.line_id !== line.id), { line_id: line.id, expected_line_version: line.version }]
			: selectedConfirmedLines.filter(item => item.line_id !== line.id);
	}
	function moveConfirmedSelected(): void {
		const target = selectedConfirmedMoveTarget?.account;
		if (!selectedView?.confirmed || !target || !confirmedMoveTargetValid || !confirmedSelectionValid) return;
		void send("account.confirmed_lines.move", { account_id: selectedView.account.id, expected_account_version: selectedView.account.version, destination_account_id: target.id, expected_destination_version: confirmedMoveTargetScope.slice(target.id.length + 1), lines: selectedConfirmedLines.map(item => ({ ...item })) });
		selectedConfirmedLines = [];
		confirmedMoveTargetID = "";
		confirmedMoveTargetScope = "";
	}
	function chooseConfirmedMoveTarget(id: string): void {
		staleConfirmedMoveTargetID = "";
		confirmedMoveTargetID = id;
		const target = confirmedMoveTargets.find(item => item.account.id === id)?.account;
		confirmedMoveTargetScope = target ? `${target.id}:${target.version}` : "";
	}
 function addLine(account: Account): void {
  const product=preparedProduct;
  if(!product||!quote||product.currency!==account.currency_code||product.currency_scale!==account.currency_scale){
   error="Selecciona de nuevo el producto y revisa sus opciones, cantidad y precio.";return;
  }
  // Explicit empty groups are intentional selections, never implicit defaults.
  void send("order.draft_line.add", {account_id:account.id, expected_account_version:account.version, product_id:product.id, expected_product_version:selectedVersion, quantity, selections:selections.map(item=>({group_id:item.group_id,option_ids:[...item.option_ids]}))});
 }

	function editLine(account: Account, line: Line): void {
		if (!permits("order.draft_line.update")) return;
		const next = prompt(`Nueva cantidad para ${line.product_name}`, String(line.quantity));
		if (next === null || !/^[1-9]\d*$/.test(next)) return;
		void send("order.draft_line.update", { account_id: account.id, expected_account_version: account.version, line_id: line.id, expected_line_version: line.version, quantity: next });
	}

	onDestroy(() => { mounted = false; });
	$effect(() => {
		// Session identity and connectivity are reactive, but the async
		// recovery must not subscribe to the pending/busy values it changes.
		const session = currentSession();
		const key = session ? JSON.stringify([session.actor_id, session.installation_id, session.csrf]) : null;
		if (key === lastSessionKey) return;
		lastSessionKey = key;
		// A context change invalidates the displayed snapshot and readiness.
		snapshot = { accounts: [], tables: [] };
		selected = "";
  chooseProduct("");
		storageReady = false;
		pending = null;
		blockedIdentity = false;
		joinTargetID = "";
		joinTargetScope = "";
		staleJoinTargetID = "";
		confirmedMoveTargetID = "";
		confirmedMoveTargetScope = "";
		staleConfirmedMoveTargetID = "";
		if (session) queueMicrotask(() => { if (stillCurrent(session)) void recover(); });
	});

</script>

<section class="orders-workspace" aria-labelledby="orders-title">
	<div class="orders-head"><div><h2 id="orders-title">Cuentas y mesas</h2><p>Pedidos sintéticos · cambios sujetos a versión y permisos vigentes.</p></div><button type="button" class="secondary-button" onclick={() => recover()} disabled={busy || !online}>Actualizar</button></div>
	{#if !online}<p class="orders-alert" role="status">Sin conexión: las mutaciones están deshabilitadas.</p>{/if}
	{#if blockedIdentity}<p class="orders-alert" role="alert">Existe una intención pendiente de otra identidad. No se muestra ni reenvía con esta sesión.</p>{/if}
	{#if pending && !blockedIdentity}<p class="orders-alert" role="status">{#if pending.disposition === "version_conflict"}El servidor rechazó la versión. Se conserva la intención original sin rebasarla ni reenviarla.{:else}Hay un cambio pendiente de confirmación.{/if} {#if pending.disposition === "version_conflict"}<button type="button" class="secondary-button" onclick={discardConflictedPending} disabled={busy || !online}>Retirar intento rechazado</button>{:else if permits(pending.body.operation)}<button type="button" class="secondary-button" onclick={() => recover(true)} disabled={busy || !online}>Recuperar o reintentar</button>{:else}No tienes permiso vigente para recuperarlo. Se conserva sin reenviar.{/if}</p>{/if}
	{#if error}<p class="orders-alert" role="alert">{error}</p>{/if}{#if message}<p class="orders-success" role="status">{message}</p>{/if}
	<div class="orders-grid">
		<section class="orders-card" aria-labelledby="accounts-heading"><h3 id="accounts-heading">Cuentas abiertas</h3>
			{#if !permissions.includes(draftPermission)}<p>Solo puedes consultar las cuentas; no tienes permiso para editarlas.</p>{/if}
			{#if !permissions.includes(tableAssignPermission)}<p>No tienes permiso para asignar mesas.</p>{/if}
			<button class="primary-button" type="button" onclick={openAccount} disabled={!permits("account.open") || busy || !online || blockedIdentity || !storageReady || !!pending}>Abrir cuenta</button>
			{#if snapshot.accounts.length === 0}<p>No hay cuentas abiertas.</p>{:else}<label for="account-select">Cuenta seleccionada</label><select id="account-select" value={selected} onchange={(event) => selectAccount(event.currentTarget.value)}>{#each snapshot.accounts as row (row.account.id)}<option value={row.account.id}>Cuenta {row.account.id.slice(0, 8)} · {row.draft_lines.length} líneas</option>{/each}</select>{/if}
		{#if selectedView}
				<div class="orders-account"><p><strong>Modalidad:</strong> {modalityName(selectedView.account.modality)} · <strong>Total:</strong> {selectedView.account.currency_code} {minorDecimal(selectedView.total_minor, selectedView.account.currency_scale)}</p>
					<label for="modality">Modalidad</label><select id="modality" value={selectedView.account.modality} onchange={(event) => setModality(selectedView.account, (event.currentTarget as HTMLSelectElement).value)} disabled={selectedView.confirmed || !permits("account.modality.set") || busy || !online || blockedIdentity || !storageReady || !!pending}><option value="unassigned" disabled>Sin asignar</option><option value="dine_in">En mesa</option><option value="takeaway">Para llevar</option><option value="counter">Mostrador</option><option value="delivery">Entrega</option><option value="preorder">Preorden</option></select>
					<label for="table-select">Mesa</label><select id="table-select" value={selectedView.account.table_id ?? ""} onchange={(event) => assign(selectedView.account, (event.currentTarget as HTMLSelectElement).value)} disabled={selectedView.confirmed || !permits("account.table.assign") || busy || !online || blockedIdentity || !storageReady || !!pending}><option value="">Sin mesa</option>{#each snapshot.tables.filter((table) => table.status === "active") as table (table.id)}<option value={table.id}>{table.name} · {table.open_accounts} cuentas</option>{/each}</select>
					<ul class="order-lines">{#each selectedView.draft_lines as line (line.id)}<li><span>{line.quantity} × {line.product_name} · {selectedView.account.currency_code} {minorDecimal(line.line_total_minor, selectedView.account.currency_scale)}{#if line.applied_options?.length}<small class="line-options">{line.applied_options.map(option=>option.option_name).join(" · ")}</small>{/if}</span><button type="button" class="secondary-button" onclick={() => editLine(selectedView.account, line)} disabled={selectedView.confirmed || !permits("order.draft_line.update") || busy || !online || blockedIdentity || !storageReady || !!pending}>Editar cantidad</button>{#if !selectedView.confirmed}<label class="transfer-line-choice"><input type="checkbox" checked={transferSelectionValid && selectedTransferLines.includes(line.id)} onchange={(event) => toggleTransferLine(line.id, event.currentTarget.checked)} disabled={!permits("account.draft.split") || busy || !online || blockedIdentity || !storageReady || !!pending} /> Dividir {line.product_name} · {line.quantity}</label>{:else}<label class="transfer-line-choice"><input type="checkbox" checked={confirmedSelectionValid && selectedConfirmedLines.some(item => item.line_id === line.id)} onchange={(event) => toggleConfirmedLine(line, event.currentTarget.checked)} disabled={!permits("account.confirmed_lines.move") || busy || !online || blockedIdentity || !storageReady || !!pending} /> Mover línea confirmada {line.product_name} · {line.quantity}</label>{/if}</li>{/each}</ul>
					{#if !selectedView.confirmed && selectedView.draft_lines.length > 0 && permits("account.draft.split")}<button class="secondary-button" type="button" onclick={splitSelected} disabled={!transferSelectionValid || busy || !online || blockedIdentity || !storageReady || !!pending}>Dividir líneas seleccionadas</button>{/if}
					{#if !selectedView.confirmed && selectedView.draft_lines.length > 0 && permits("account.draft.join")}
						<label for="join-target">Integrar esta cuenta en</label><select id="join-target" value={joinTargetID} onchange={(event) => chooseJoinTarget(event.currentTarget.value)} disabled={busy || !online || blockedIdentity || !storageReady || !!pending}><option value="">Selecciona otra cuenta compatible</option>{#each joinTargets as candidate (candidate.account.id)}<option value={candidate.account.id}>Cuenta {candidate.account.id.slice(0, 8)} · versión {candidate.account.version} · {minorDecimal(candidate.total_minor, candidate.account.currency_scale)}</option>{/each}</select>
						{#if staleJoinTargetID}<p class="orders-alert" role="status">La selección anterior de destino quedó sin confirmar. {#if staleJoinTarget}La cuenta ahora tiene versión {staleJoinTarget.account.version} y total {staleJoinTarget.account.currency_code} {minorDecimal(staleJoinTarget.total_minor, staleJoinTarget.account.currency_scale)}.{:else}La cuenta ya no está disponible.{/if} Selecciona otra vez un destino para revisar estos datos.</p>{/if}
						<button class="secondary-button" type="button" onclick={joinSelected} disabled={!joinTargetValid || busy || !online || blockedIdentity || !storageReady || !!pending}>Integrar cuenta</button>
					{/if}
					{#if selectedView.confirmed && selectedView.draft_lines.length > 0 && permits("account.confirmed_lines.move")}
						<label for="confirmed-move-target">Mover líneas confirmadas a</label><select id="confirmed-move-target" value={confirmedMoveTargetID} onchange={(event) => chooseConfirmedMoveTarget(event.currentTarget.value)} disabled={busy || !online || blockedIdentity || !storageReady || !!pending}><option value="">Selecciona otra cuenta confirmada compatible</option>{#each confirmedMoveTargets as candidate (candidate.account.id)}<option value={candidate.account.id}>Cuenta {candidate.account.id.slice(0, 8)} · versión {candidate.account.version} · {minorDecimal(candidate.total_minor, candidate.account.currency_scale)}</option>{/each}</select>
						{#if staleConfirmedMoveTargetID}<p class="orders-alert" role="status">La selección anterior de destino quedó sin confirmar. {#if staleConfirmedMoveTarget}La cuenta ahora tiene versión {staleConfirmedMoveTarget.account.version} y total {staleConfirmedMoveTarget.account.currency_code} {minorDecimal(staleConfirmedMoveTarget.total_minor, staleConfirmedMoveTarget.account.currency_scale)}.{:else}La cuenta ya no está disponible.{/if} Selecciona otra vez un destino para revisar estos datos.</p>{/if}
						<button class="secondary-button" type="button" onclick={moveConfirmedSelected} disabled={!confirmedMoveTargetValid || !confirmedSelectionValid || busy || !online || blockedIdentity || !storageReady || !!pending}>Mover líneas confirmadas</button>
					{/if}
					{#if !selectedView.confirmed && permissions.includes(draftPermission)}
     <form aria-label="Añadir producto a cuenta" onsubmit={(event) => { event.preventDefault(); addLine(selectedView.account); }}>
      <label for="product-select">Producto</label>
      <select id="product-select" name="product" value={selectedProduct} onchange={(event)=>chooseProduct(event.currentTarget.value)} required>
       <option value="">Seleccionar producto</option>
       {#each products.filter((product) => product.active) as product (product.id)}
       <option value={product.id}>{product.name} · {product.currency} {product.price}{product.choice_groups.length?" (base)":""}</option>
       {/each}
      </select>
      {#if selectedProduct && !preparedProduct}
       <p>El catálogo cambió. Revisa la nueva versión antes de añadir.</p>
       <button type="button" class="secondary-button" onclick={()=>chooseProduct(selectedProduct)}>Actualizar selección</button>
      {/if}
      {#if preparedProduct}
       {#each preparedProduct.choice_groups as group (group.id)}
        <fieldset class="order-choices">
         <legend>{group.name} · {group.min_selections}–{group.max_selections} opciones</legend>
         {#each group.options as option (option.id)}
          <label class="order-choice">
           <input type="checkbox" name={"choice-"+group.id} value={option.id} checked={choiceChecked(group.id,option.id)}
            disabled={busy||!online||(!choiceChecked(group.id,option.id)&&choiceFull(group.id,group.max_selections))}
            onchange={(event)=>toggleChoice(group.id,option.id,event.currentTarget.checked,group.max_selections)} />
           <span>{option.name} · {preparedProduct.currency} {option.price_delta_minor.startsWith("-")?"":"+"}{minorDecimal(option.price_delta_minor,preparedProduct.currency_scale)}</span>
          </label>
         {/each}
        </fieldset>
       {/each}
      {/if}
      <label for="quantity">Cantidad</label><input id="quantity" name="quantity" maxlength="19" inputmode="numeric" pattern="[1-9][0-9]*" bind:value={quantity} required />
      {#if preparedProduct && quote}
       <p class="order-quote" role="status">Precio unitario: {preparedProduct.currency} {minorDecimal(quote.unit,preparedProduct.currency_scale)} · <strong>Total de la línea: {preparedProduct.currency} {minorDecimal(quote.total,preparedProduct.currency_scale)}</strong></p>
      {:else if preparedProduct}<p>Completa las opciones y una cantidad válida para ver el precio.</p>{/if}
      <button type="submit" class="primary-button" disabled={busy || !online || blockedIdentity || !storageReady || !!pending}>Añadir línea</button>
     </form>{:else if selectedView.confirmed}<p>Cuenta confirmada: las líneas están bloqueadas.</p>{/if}
				</div>
			{/if}
		</section>
		<section class="orders-card" aria-labelledby="tables-heading"><h3 id="tables-heading">Mesas</h3>{#if permissions.includes(tableManagePermission)}<form onsubmit={(event) => { event.preventDefault(); createTable(); }}><label for="new-table">Nombre de mesa</label><input id="new-table" bind:value={tableName} maxlength="80" required /><button class="secondary-button" type="submit" disabled={busy || !online || blockedIdentity || !storageReady || !!pending}>Crear mesa</button></form>{:else}<p>Solo puedes consultar las mesas; no tienes permiso para administrarlas.</p>{/if}<ul class="order-lines">{#each snapshot.tables as table (table.id)}<li><span>{table.name} · {table.status} · {table.open_accounts} cuentas</span>{#if permissions.includes(tableManagePermission) && table.status === "active" && table.open_accounts === 0}<button class="secondary-button" type="button" onclick={() => void send("table.archive", { table_id: table.id, expected_account_version: table.version })} disabled={busy || !online || blockedIdentity || !storageReady || !!pending}>Archivar</button>{/if}</li>{/each}</ul></section>
	</div>
	<p class="synthetic-notice">Datos ficticios y temporales. No introduzcas datos reales. Las cuentas aún no envían a cocina ni procesan pagos.</p>
</section>

<script module lang="ts">
	function minorDecimal(value: string, scale: number): string { const digits = value.replace(/^-/, ""); if (scale === 0) return (value.startsWith("-") ? "−" : "") + digits; const padded = digits.padStart(scale + 1, "0"); return `${value.startsWith("-") ? "−" : ""}${padded.slice(0, -scale)}.${scale ? padded.slice(-scale) : ""}`; }
	function modalityName(value: string): string { return ({ unassigned: "Sin asignar", dine_in: "En mesa", takeaway: "Para llevar", counter: "Mostrador", delivery: "Entrega", preorder: "Preorden" } as Record<string, string>)[value] ?? "Modalidad no disponible"; }
</script>

<style>
	.transfer-line-choice { display: inline-flex; align-items: center; gap: 0.55rem; min-height: 2.75rem; padding: 0.25rem 0.5rem; cursor: pointer; }
	.transfer-line-choice input { width: 1.2rem; height: 1.2rem; margin: 0; }
	.orders-alert[role="status"] { line-height: 1.5; }
</style>
