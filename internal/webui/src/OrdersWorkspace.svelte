<script lang="ts">
	import { onMount } from "svelte";
	import { clearPendingOrder, loadPendingOrder, savePendingOrder, type OrdersClientContext, type PendingOrder } from "./pending-orders";

	type Product = { id: string; name: string; price: string; currency: string; active: boolean; version: string };
	type Line = { id: string; product_name: string; quantity: number; unit_price_minor: string; line_total_minor: string; version: number };
	type Account = { id: string; version: number; modality: string; table_id?: string; currency_code: string; currency_scale: number };
	type AccountView = { account: Account; draft_lines: Line[]; total_minor: string; confirmed: boolean };
	type Table = { id: string; name: string; status: string; version: number; open_accounts: number };
	type Snapshot = { accounts: AccountView[]; tables: Table[] };
	let { csrf, context, products, online }: { csrf: string; context: OrdersClientContext | null; products: Product[]; online: boolean } = $props();
	let snapshot = $state<Snapshot>({ accounts: [], tables: [] });
	let selected = $state("");
	let selectedProduct = $state("");
	let quantity = $state("1");
	let tableName = $state("");
	let message = $state("");
	let error = $state("");
	let busy = $state(false);
	let pending = $state<PendingOrder | null>(null);
	let blockedIdentity = $state(false);
	let mounted = false;
	let selectedView = $derived(snapshot.accounts.find((item) => item.account.id === selected));
	const esc = (value: string) => encodeURIComponent(value);

	async function load(): Promise<void> {
		if (!csrf || !online) return;
		try {
			const response = await fetch("/api/orders", { credentials: "same-origin", cache: "no-store", headers: { "X-CSRF-Token": csrf }, signal: AbortSignal.timeout(8000) });
			if (!response.ok) throw new Error("No se pudo consultar cuentas y mesas.");
			const body: unknown = await response.json();
			if (!body || typeof body !== "object" || !Array.isArray((body as Snapshot).accounts) || !Array.isArray((body as Snapshot).tables)) throw new Error("Respuesta inválida.");
			snapshot = body as Snapshot;
			if (!selected && snapshot.accounts[0]) selected = snapshot.accounts[0].account.id;
			error = "";
		} catch (cause) { error = cause instanceof Error ? cause.message : "No se pudo actualizar."; }
	}

	async function reconcile(): Promise<boolean> {
		if (!pending || !context || pending.actor_id !== context.actor_id || pending.installation_id !== context.installation_id) {
			blockedIdentity = Boolean(pending);
			return false;
		}
		blockedIdentity = false;
		const response = await fetch("/api/orders/reconcile", { method: "POST", credentials: "same-origin", cache: "no-store", signal: AbortSignal.timeout(8000), headers: { "Content-Type": "application/json", "X-CSRF-Token": csrf }, body: JSON.stringify(pending.body) });
		if (!response.ok) return false;
		const result = await response.json() as { confirmed?: boolean };
		if (result.confirmed) { await clearPendingOrder(); pending = null; message = "Se recuperó el resultado confirmado."; await load(); return true; }
		return false;
	}

	async function handleKnownConflict(response: Response): Promise<never> {
		let code = "";
		try { const payload = await response.json() as { code?: string }; code = payload.code ?? ""; } catch { /* retain ambiguity */ }
		if (["version_conflict", "invalid_command", "invalid_quantity", "not_found"].includes(code)) {
			await clearPendingOrder(); pending = null;
			throw new Error("El servidor confirmó que no aplicó este intento. Actualiza y prepara uno nuevo.");
		}
		throw new Error("El resultado sigue incierto. Se conserva la misma clave para reconciliarla; no generes otro intento.");
	}

	async function send(operation: string, fields: Record<string, unknown>): Promise<void> {
		if (busy || !online || !csrf || !context) { error = "La sesión o la conexión no está lista."; return; }
		busy = true; error = ""; message = "";
		try {
			if (pending && (pending.actor_id !== context.actor_id || pending.installation_id !== context.installation_id)) { blockedIdentity = true; throw new Error("Hay una intención pendiente de otra identidad. Inicia esa misma identidad para reconciliarla."); }
			if (pending) {
				if (await reconcile()) return;
				// A pending command is always retried with its original key and body.
				const response = await fetch("/api/orders/mutations", { method: "POST", credentials: "same-origin", cache: "no-store", signal: AbortSignal.timeout(8000), headers: { "Content-Type": "application/json", "X-CSRF-Token": csrf }, body: JSON.stringify(pending.body) });
				if (response.status === 409) await handleKnownConflict(response);
				if (!response.ok) throw new Error("El resultado sigue incierto; conserva la intención y vuelve a conectar para reconciliarla.");
				await clearPendingOrder(); pending = null; message = "Cambio guardado."; await load(); return;
			}
			const body = { operation, idempotency_key: crypto.randomUUID(), ...fields };
			const entry: PendingOrder = { actor_id: context.actor_id, installation_id: context.installation_id, body };
			await savePendingOrder(entry); pending = entry;
			const response = await fetch("/api/orders/mutations", { method: "POST", credentials: "same-origin", cache: "no-store", signal: AbortSignal.timeout(8000), headers: { "Content-Type": "application/json", "X-CSRF-Token": csrf }, body: JSON.stringify(body) });
			if (response.status === 409) await handleKnownConflict(response);
			if (!response.ok) throw new Error("No llegó confirmación. La intención quedó guardada para reconciliarla.");
			await clearPendingOrder(); pending = null; message = "Cambio guardado."; await load();
		} catch (cause) { error = cause instanceof Error ? cause.message : "No se pudo completar el cambio."; }
		finally { busy = false; }
	}

	function openAccount(): void { void send("account.open", {}); }
	function setModality(account: Account, modality: string): void { void send("account.modality.set", { account_id: account.id, expected_account_version: String(account.version), modality }); }
	function assign(account: Account, tableID: string): void { void send("account.table.assign", { account_id: account.id, expected_account_version: String(account.version), table_id: tableID }); }
	function createTable(): void { void send("table.create", { name: tableName }); tableName = ""; }
	function addLine(account: Account): void {
		const product = products.find((item) => item.id === selectedProduct && item.active);
		if (!product || !/^[1-9]\d*$/.test(quantity)) { error = "Elige un producto activo y una cantidad positiva."; return; }
		void send("order.draft_line.add", { account_id: account.id, expected_account_version: String(account.version), product_id: product.id, expected_product_version: product.version, quantity });
	}
	function editLine(account: Account, line: Line): void {
		const next = prompt(`Nueva cantidad para ${line.product_name}`, String(line.quantity));
		if (next === null || !/^[1-9]\d*$/.test(next)) return;
		void send("order.draft_line.update", { account_id: account.id, expected_account_version: String(account.version), line_id: line.id, expected_line_version: String(line.version), quantity: next });
	}

	onMount(() => { mounted = true; void (async () => { try { pending = (await loadPendingOrder()) ?? null; } catch { error = "El almacenamiento seguro del borrador no está disponible; no se enviarán cambios."; } await load(); if (pending) await reconcile(); })(); });
	$effect(() => { if (mounted && csrf && context && online) { void load(); if (pending) void reconcile(); } });
</script>

<section class="orders-workspace" aria-labelledby="orders-title">
	<div class="orders-head"><div><h2 id="orders-title">Cuentas y mesas</h2><p>Pedidos sintéticos · cambios sujetos a versión y permisos vigentes.</p></div><button type="button" class="secondary-button" onclick={() => load()} disabled={busy || !online}>Actualizar</button></div>
	{#if !online}<p class="orders-alert" role="status">Sin conexión: las mutaciones están deshabilitadas.</p>{/if}
	{#if blockedIdentity}<p class="orders-alert" role="alert">Existe una intención pendiente de otra identidad. No se muestra ni reenvía con esta sesión.</p>{/if}
	{#if error}<p class="orders-alert" role="alert">{error}</p>{/if}{#if message}<p class="orders-success" role="status">{message}</p>{/if}
	<div class="orders-grid">
		<section class="orders-card" aria-labelledby="accounts-heading"><h3 id="accounts-heading">Cuentas abiertas</h3>
			<button class="primary-button" type="button" onclick={openAccount} disabled={busy || !online || blockedIdentity}>Abrir cuenta</button>
			{#if snapshot.accounts.length === 0}<p>No hay cuentas abiertas.</p>{:else}<label for="account-select">Cuenta seleccionada</label><select id="account-select" bind:value={selected}>{#each snapshot.accounts as row (row.account.id)}<option value={row.account.id}>Cuenta {row.account.id.slice(0, 8)} · {row.draft_lines.length} líneas</option>{/each}</select>{/if}
		{#if selectedView}
				<div class="orders-account"><p><strong>Modalidad:</strong> {selectedView.account.modality} · <strong>Total:</strong> {selectedView.account.currency_code} {minorDecimal(selectedView.total_minor, selectedView.account.currency_scale)}</p>
					<label for="modality">Modalidad</label><select id="modality" value={selectedView.account.modality === "unassigned" ? "dine_in" : selectedView.account.modality} onchange={(event) => setModality(selectedView.account, (event.currentTarget as HTMLSelectElement).value)} disabled={busy || !online || blockedIdentity}><option value="dine_in">En mesa</option><option value="takeaway">Para llevar</option><option value="counter">Mostrador</option><option value="delivery">Entrega</option><option value="preorder">Preorden</option></select>
					<label for="table-select">Mesa</label><select id="table-select" value={selectedView.account.table_id ?? ""} onchange={(event) => assign(selectedView.account, (event.currentTarget as HTMLSelectElement).value)} disabled={busy || !online || blockedIdentity}><option value="">Sin mesa</option>{#each snapshot.tables.filter((table) => table.status === "active") as table (table.id)}<option value={table.id}>{table.name} · {table.open_accounts} cuentas</option>{/each}</select>
					<ul class="order-lines">{#each selectedView.draft_lines as line (line.id)}<li><span>{line.quantity} × {line.product_name} · {selectedView.account.currency_code} {minorDecimal(line.line_total_minor, selectedView.account.currency_scale)}</span><button type="button" class="secondary-button" onclick={() => editLine(selectedView.account, line)} disabled={busy || !online || blockedIdentity}>Editar cantidad</button></li>{/each}</ul>
					{#if !selectedView.confirmed}<form onsubmit={(event) => { event.preventDefault(); addLine(selectedView.account); }}><label for="product-select">Producto</label><select id="product-select" bind:value={selectedProduct} required><option value="">Seleccionar producto</option>{#each products.filter((product) => product.active) as product (product.id)}<option value={product.id}>{product.name} · {product.currency} {product.price}</option>{/each}</select><label for="quantity">Cantidad</label><input id="quantity" inputmode="numeric" pattern="[1-9][0-9]*" bind:value={quantity} required /><button type="submit" class="primary-button" disabled={busy || !online || blockedIdentity}>Añadir línea</button></form>{:else}<p>Cuenta confirmada: las líneas están bloqueadas.</p>{/if}
				</div>
			{/if}
		</section>
		<section class="orders-card" aria-labelledby="tables-heading"><h3 id="tables-heading">Mesas</h3><form onsubmit={(event) => { event.preventDefault(); createTable(); }}><label for="new-table">Nombre de mesa</label><input id="new-table" bind:value={tableName} maxlength="80" required /><button class="secondary-button" type="submit" disabled={busy || !online || blockedIdentity}>Crear mesa</button></form><ul class="order-lines">{#each snapshot.tables as table (table.id)}<li><span>{table.name} · {table.status} · {table.open_accounts} cuentas</span>{#if table.status === "active" && table.open_accounts === 0}<button class="secondary-button" type="button" onclick={() => void send("table.archive", { table_id: table.id, expected_account_version: String(table.version) })} disabled={busy || !online || blockedIdentity}>Archivar</button>{/if}</li>{/each}</ul></section>
	</div>
	<p class="synthetic-notice">Datos ficticios y temporales. No introduzcas datos reales. Las cuentas aún no envían a cocina ni procesan pagos.</p>
</section>

<script module lang="ts">
	function minorDecimal(value: string, scale: number): string { const digits = value.replace(/^-/, ""); const padded = digits.padStart(scale + 1, "0"); return `${value.startsWith("-") ? "−" : ""}${padded.slice(0, -scale)}.${scale ? padded.slice(-scale) : ""}`; }
</script>
