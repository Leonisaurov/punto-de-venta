<script lang="ts">
	import { onDestroy, onMount } from "svelte";
	import {
		clearPendingPreparation, loadPendingPreparation, markPendingPreparationConflict,
		savePendingPreparation, type OrdersClientContext, type PendingOrder,
	} from "./pending-orders";

	type Station = { id: string; code: string; name: string };
	type Task = {
		task_id: string; station_code: string; step_code: string; table?: string; modality: string;
		product: string; options: Array<{group_name:string;option_name:string}>; quantity: string; state: "pending" | "in_progress" | "prepared"; version: string; created_at: string;
	};
	let { csrf, context, permissions, online }: { csrf: string; context: OrdersClientContext | null; permissions: string[]; online: boolean } = $props();
	let stations = $state<Station[]>([]);
	let selectedStation = $state("");
	let tasks = $state<Task[]>([]);
	let busy = $state(false);
	let ready = $state(false);
	let networkAvailable = $state(typeof navigator === "undefined" || navigator.onLine);
	let pendingByTask = $state.raw<Record<string, PendingOrder>>({});
	let pendingOtherByTask = $state<Record<string, boolean>>({});
	let notice = $state("");
	let error = $state("");
	let requestSequence = 0;
	let busyOwner = 0;
	let identityKey = "";
	let mounted = true;
	let authorizedToRead = $derived(permissions.includes("orders.preparation.read"));
	let authorizedToWork = $derived(permissions.includes("orders.preparation.work"));
	let activeStation = $derived(stations.find(station => station.id === selectedStation));
	let canAct = $derived(online && networkAvailable && authorizedToWork && !!activeStation && ready && !busy);

	type Session = { csrf: string; actor_id: string; installation_id: string };
	function currentSession(): Session | null {
		return mounted && online && networkAvailable && csrf && context ? { csrf, actor_id: context.actor_id, installation_id: context.installation_id } : null;
	}
	function stillCurrent(session: Session, sequence?: number): boolean {
		const current = currentSession();
		return !!current && current.csrf === session.csrf && current.actor_id === session.actor_id && current.installation_id === session.installation_id && (sequence === undefined || sequence === requestSequence);
	}
	function owns(intent: PendingOrder, session: Session): boolean {
		return intent.actor_id === session.actor_id && intent.installation_id === session.installation_id;
	}
	function clearQueuePreservingStation(): void {
		requestSequence++;
		busyOwner = 0;
		busy = false;
		tasks = [];
		pendingByTask = {};
		pendingOtherByTask = {};
		ready = false;
	}
	function clearProtected(): void {
		clearQueuePreservingStation();
		stations = [];
		selectedStation = "";
	}
	function denyCurrentAccess(status: number): void {
		clearProtected();
		notice = "";
		error = status === 401
			? "La sesión caducó. Se ocultaron las tareas. Inicia sesión de nuevo."
			: "Ya no puedes acceder a esta estación. Se ocultaron sus datos; comprueba tu acceso antes de continuar.";
	}
	function isAccessDenied(status: number): boolean { return status === 401 || status === 403 || status === 404; }
	const conflictMessage = "La tarea se actualizó en otro dispositivo. Revisa los datos y vuelve a intentarlo.";

	function validStations(value: unknown): value is { stations: Station[] } {
		return isRecord(value) && Array.isArray(value.stations) && value.stations.every(item => isRecord(item) && typeof item.id === "string" && typeof item.code === "string" && typeof item.name === "string");
	}
	function validTasks(value: unknown): value is { tasks: Task[] } {
		return isRecord(value) && Array.isArray(value.tasks) && value.tasks.length <= 200 && value.tasks.every(item => isRecord(item) &&
			typeof item.task_id === "string" && typeof item.station_code === "string" && typeof item.step_code === "string" &&
			(typeof item.table === "undefined" || typeof item.table === "string") && typeof item.modality === "string" &&
			typeof item.product === "string" && Array.isArray(item.options) && item.options.every(option => isRecord(option) && typeof option.group_name === "string" && typeof option.option_name === "string") && typeof item.quantity === "string" && /^(0|[1-9][0-9]*)$/.test(item.quantity) &&
			(item.state === "pending" || item.state === "in_progress" || item.state === "prepared") &&
			typeof item.version === "string" && /^(0|[1-9][0-9]*)$/.test(item.version) && typeof item.created_at === "string" && Number.isFinite(Date.parse(item.created_at)));
	}
	function isRecord(value: unknown): value is Record<string, unknown> { return !!value && typeof value === "object" && !Array.isArray(value); }

	function taskIntent(taskID: string): PendingOrder | null { return pendingByTask[taskID] ?? null; }
	function taskIntentOther(taskID: string): boolean { return pendingOtherByTask[taskID] ?? false; }
	function taskCanAct(taskID: string): boolean { return canAct && !taskIntent(taskID) && !taskIntentOther(taskID); }
	async function readPending(session: Session, items: Task[], sequence?: number): Promise<void> {
		const own: Record<string, PendingOrder> = {};
		const other: Record<string, boolean> = {};
		for (const task of items) {
			const entry = await loadPendingPreparation(task.task_id);
			if (!stillCurrent(session, sequence)) return;
			if (entry && owns(entry, session)) own[task.task_id] = entry;
			else if (entry) other[task.task_id] = true;
		}
		pendingByTask = own;
		pendingOtherByTask = other;
	}

	async function refresh(): Promise<void> {
		const session = currentSession();
		if (!session || !authorizedToRead) {
			clearProtected();
			if (online && networkAvailable && !authorizedToRead) error = "No tienes permiso vigente para consultar una estación.";
			return;
		}
		const sequence = ++requestSequence;
		busyOwner = sequence;
		busy = true;
		let stationListReady = false;
		error = "";
		notice = "";
		try {
			const response = await fetch("/api/preparation/stations", { credentials: "same-origin", cache: "no-store", headers: { "X-CSRF-Token": session.csrf }, signal: AbortSignal.timeout(8000) });
			if (!stillCurrent(session, sequence)) return;
			if (isAccessDenied(response.status)) { denyCurrentAccess(response.status); return; }
			if (!response.ok) throw new Error("No se pudo actualizar el tablero. Comprueba la conexión e inténtalo de nuevo.");
			const payload: unknown = await response.json();
			if (!stillCurrent(session, sequence)) return;
			if (!validStations(payload)) throw new Error("La lista de estaciones no es válida.");
			stations = payload.stations;
			stationListReady = true;
			if (!stations.some(station => station.id === selectedStation)) selectedStation = stations[0]?.id ?? "";
			if (!selectedStation) { tasks = []; ready = true; return; }
			await loadQueue(session, sequence, selectedStation);
			if (!stillCurrent(session, sequence)) return;
			await readPending(session, tasks, sequence);
		} catch (cause) {
			if (stillCurrent(session, sequence)) {
				if (stationListReady) clearQueuePreservingStation(); else clearProtected();
				error = cause instanceof Error ? cause.message : "No se pudo consultar la estación. El tablero se ocultó.";
			}
		} finally { if (busyOwner === sequence) { busyOwner = 0; busy = false; } }
	}

	async function loadQueue(session: Session, sequence: number, stationID: string): Promise<void> {
		const response = await fetch(`/api/preparation/queue?station_id=${encodeURIComponent(stationID)}`, { credentials: "same-origin", cache: "no-store", headers: { "X-CSRF-Token": session.csrf }, signal: AbortSignal.timeout(8000) });
		if (!stillCurrent(session, sequence)) return;
		if (isAccessDenied(response.status)) { denyCurrentAccess(response.status); return; }
		if (!response.ok) throw new Error("No se pudo cargar la cola. Comprueba la conexión e inténtalo de nuevo.");
		const payload: unknown = await response.json();
		if (!stillCurrent(session, sequence)) return;
		if (!validTasks(payload)) throw new Error("La cola de tareas no es válida.");
		tasks = payload.tasks;
		ready = true;
	}

	async function chooseStation(event: Event): Promise<void> {
		const next = (event.currentTarget as HTMLSelectElement).value;
		if (!stations.some(station => station.id === next)) return;
		selectedStation = next;
		tasks = [];
		ready = false;
		const session = currentSession();
		if (!session) return;
		const sequence = ++requestSequence;
		busy = true;
		busyOwner = sequence;
		error = "";
		try { await loadQueue(session, sequence, next); if (!stillCurrent(session, sequence)) return; await readPending(session, tasks, sequence); }
		catch (cause) { if (stillCurrent(session, sequence)) { clearQueuePreservingStation(); error = cause instanceof Error ? cause.message : "No se pudo consultar la estación."; } }
		finally { if (busyOwner === sequence) { busyOwner = 0; busy = false; } }
	}

	async function transition(task: Task, nextState: "in_progress" | "prepared"): Promise<void> {
		const session = currentSession();
		if (!session || !activeStation || !taskCanAct(task.task_id)) { error = "La sesión, conexión o autorización no está disponible."; return; }
		const sequence = ++requestSequence;
		busyOwner = sequence;
		busy = true;
		error = "";
		notice = "";
		try {
			await readPending(session, tasks, sequence);
			if (!stillCurrent(session, sequence)) return;
			if (taskIntent(task.task_id) || taskIntentOther(task.task_id)) throw new Error("Esta tarea tiene una intención pendiente. Comprueba el resultado antes de continuar.");
			if (!authorizedToWork) throw new Error("No tienes permiso vigente para cambiar el estado.");
			const entry: PendingOrder = { actor_id: session.actor_id, installation_id: session.installation_id, body: {
				operation: "preparation.task.transition", idempotency_key: crypto.randomUUID(), task_id: task.task_id,
				expected_task_version: task.version, next_state: nextState,
			} };
			if (!await savePendingPreparation(task.task_id, entry)) { await readPending(session, tasks, sequence); throw new Error("Otra pestaña guardó una intención para esta tarea. Revísala antes de continuar."); }
			if (!stillCurrent(session, sequence)) return;
			pendingByTask = { ...pendingByTask, [task.task_id]: entry };
			const response = await fetch("/api/orders/mutations", { method: "POST", credentials: "same-origin", cache: "no-store", signal: AbortSignal.timeout(8000), headers: { "Content-Type": "application/json", "X-CSRF-Token": session.csrf }, body: JSON.stringify(entry.body) });
			if (!stillCurrent(session, sequence)) return;
			if (response.status === 409) {
				await markPendingPreparationConflict(task.task_id, entry);
				await refresh();
				if (stations.length > 0) notice = conflictMessage;
				return;
			}
			if (isAccessDenied(response.status)) { denyCurrentAccess(response.status); return; }
			if (!response.ok) {
				throw new Error("No pudimos confirmar si el cambio se guardó. Consulta el resultado antes de volver a intentarlo.");
			}
			await response.json();
			if (!stillCurrent(session, sequence)) return;
			await clearPendingPreparation(task.task_id, entry);
			const remaining = { ...pendingByTask }; delete remaining[task.task_id]; pendingByTask = remaining;
			await refresh();
			if (stations.length > 0) notice = nextState === "in_progress" ? "La tarea quedó en preparación." : "La tarea quedó preparada.";
		} catch (cause) { if (stillCurrent(session, sequence)) error = cause instanceof Error ? cause.message : "Resultado incierto; no se reintentó."; }
		finally { if (busyOwner === sequence) { busyOwner = 0; busy = false; } }
	}

	async function reconcile(taskID: string): Promise<void> {
		const session = currentSession();
		const entry = taskIntent(taskID);
		if (!session || !entry || !owns(entry, session) || !authorizedToWork || busy) return;
		const sequence = ++requestSequence;
		busyOwner = sequence;
		busy = true;
		error = "";
		try {
			const response = await fetch("/api/orders/reconcile", { method: "POST", credentials: "same-origin", cache: "no-store", signal: AbortSignal.timeout(8000), headers: { "Content-Type": "application/json", "X-CSRF-Token": session.csrf }, body: JSON.stringify(entry.body) });
			if (!stillCurrent(session, sequence)) return;
			if (isAccessDenied(response.status)) { denyCurrentAccess(response.status); return; }
			if (!response.ok) throw new Error("No se pudo consultar el resultado. El cambio podría seguir en curso.");
			const body: unknown = await response.json();
			if (!stillCurrent(session, sequence)) return;
			if (!isRecord(body) || typeof body.confirmed !== "boolean") throw new Error("No se pudo validar la respuesta de reconciliación.");
			if (!body.confirmed) { notice = "Todavía no encontramos una confirmación. El cambio podría seguir en curso; consulta de nuevo antes de volver a enviarlo."; return; }
			await clearPendingPreparation(taskID, entry);
			if (!stillCurrent(session, sequence)) return;
			const remaining = { ...pendingByTask }; delete remaining[taskID]; pendingByTask = remaining;
			await refresh();
			if (stations.length > 0) notice = "El cambio se guardó y la cola se actualizó.";
		} catch (cause) { if (stillCurrent(session, sequence)) error = cause instanceof Error ? cause.message : "No se pudo reconciliar."; }
		finally { if (busyOwner === sequence) { busyOwner = 0; busy = false; } }
	}

	async function retrySameIntent(taskID: string): Promise<void> {
		const session = currentSession();
		const entry = taskIntent(taskID);
		if (!session || !entry || !owns(entry, session) || !authorizedToWork || entry.disposition === "version_conflict" || busy) return;
		const sequence = ++requestSequence;
		busyOwner = sequence; busy = true; error = "";
		try {
			const response = await fetch("/api/orders/mutations", { method: "POST", credentials: "same-origin", cache: "no-store", signal: AbortSignal.timeout(8000), headers: { "Content-Type": "application/json", "X-CSRF-Token": session.csrf }, body: JSON.stringify(entry.body) });
			if (!stillCurrent(session, sequence)) return;
			if (response.status === 409) {
				await markPendingPreparationConflict(taskID, entry);
				await refresh();
				if (stations.length > 0) notice = conflictMessage;
				return;
			}
			if (isAccessDenied(response.status)) { denyCurrentAccess(response.status); return; }
			if (!response.ok) throw new Error("No pudimos confirmar si el cambio se guardó. Consulta el resultado antes de volver a intentarlo.");
			await response.json();
			if (!stillCurrent(session, sequence)) return;
			await clearPendingPreparation(taskID, entry);
			const remaining = { ...pendingByTask }; delete remaining[taskID]; pendingByTask = remaining;
			await refresh();
			if (stations.length > 0) notice = "El cambio se guardó y la cola se actualizó.";
		} catch (cause) { if (stillCurrent(session, sequence)) error = cause instanceof Error ? cause.message : "No se pudo recuperar la intención."; }
		finally { if (busyOwner === sequence) { busyOwner = 0; busy = false; } }
	}

	async function discardConflict(taskID: string): Promise<void> {
		const session = currentSession();
		const entry = taskIntent(taskID);
		if (!session || !entry || entry.disposition !== "version_conflict" || !owns(entry, session) || busy) return;
		const sequence = ++requestSequence;
		busyOwner = sequence;
		busy = true;
		try {
			if (await clearPendingPreparation(taskID, entry) && stillCurrent(session, sequence)) {
				const remaining = { ...pendingByTask }; delete remaining[taskID]; pendingByTask = remaining;
				await refresh();
				if (stations.length > 0) notice = "La cola está actualizada. Revisa la tarea antes de continuar.";
			}
		} catch { if (stillCurrent(session, sequence)) error = "No se pudo retirar el conflicto."; }
		finally { if (busyOwner === sequence) { busyOwner = 0; busy = false; } }
	}

	function modalityLabel(value: string): string {
		return ({ dine_in: "En mesa", takeaway: "Para llevar", counter: "Mostrador", delivery: "Entrega", preorder: "Pedido anticipado" } as Record<string, string>)[value] ?? "Modalidad registrada";
	}
	function stateLabel(value: Task["state"]): string { return value === "pending" ? "Pendiente" : value === "in_progress" ? "En preparación" : "Preparado"; }
	function stepLabel(value: string): string { return ({ cook: "Preparación", plate: "Emplatado", pour: "Bebidas", shared: "Trabajo compartido" } as Record<string, string>)[value] ?? "Tarea de estación"; }
	function createdLabel(value: string): string { return new Intl.DateTimeFormat("es-MX", { dateStyle: "short", timeStyle: "short" }).format(new Date(value)); }
	function revalidateOnFocus(): void { void refresh(); }
	function clearOnVisibilityChange(): void { if (document.visibilityState === "visible") void refresh(); else clearProtected(); }
	function updateConnection(): void { networkAvailable = navigator.onLine; if (!networkAvailable) clearProtected(); else void refresh(); }

	onMount(() => {
		window.addEventListener("focus", revalidateOnFocus);
		document.addEventListener("visibilitychange", clearOnVisibilityChange);
		window.addEventListener("online", updateConnection);
		window.addEventListener("offline", updateConnection);
		return () => {
			mounted = false;
			window.removeEventListener("focus", revalidateOnFocus);
			document.removeEventListener("visibilitychange", clearOnVisibilityChange);
			window.removeEventListener("online", updateConnection);
			window.removeEventListener("offline", updateConnection);
		};
	});

	$effect(() => {
		const key = context ? `${context.actor_id}:${context.installation_id}:${csrf}` : "";
		if (key !== identityKey) {
			identityKey = key;
			clearProtected();
		}
		if (online && networkAvailable && key) void refresh();
		else clearProtected();
	});

	onDestroy(() => { mounted = false; requestSequence++; clearProtected(); });
</script>

<section class="prep-workspace" aria-labelledby="prep-title">
	<header class="prep-header">
		<div><h2 id="prep-title">Estación de preparación</h2><p>Tareas de preparación de esta estación</p></div>
		<button type="button" class="prep-button secondary" onclick={() => void refresh()} disabled={busy || !online || !networkAvailable || !authorizedToRead}>Actualizar tablero</button>
	</header>

	{#if !online || !networkAvailable}
		<p class="prep-alert" role="status">Sin conexión. Se ocultó el contenido protegido. No se enviará ninguna acción.</p>
	{/if}
	{#if error}<p class="prep-alert" role="alert">{error}</p>{/if}
	{#if notice}<p class="prep-notice" role="status">{notice}</p>{/if}

	{#if !authorizedToRead}
		<p class="prep-empty">No hay permiso vigente para consultar estaciones.</p>
	{:else if stations.length > 0}
		<div class="prep-selector"><label for="prep-station">Estación autorizada</label>
			<select id="prep-station" value={selectedStation} onchange={chooseStation} disabled={busy || !online || !networkAvailable}>
				{#each stations as station (station.id)}<option value={station.id}>{station.name}</option>{/each}
			</select>
		</div>
		{#if busy && !ready}<p class="prep-empty" aria-live="polite">Actualizando estación…</p>
		{:else if tasks.length === 0}<p class="prep-empty">No hay tareas en esta estación.</p>
		{:else}
			<ul class="prep-list" aria-label="Tareas de la estación">
				{#each tasks as task (task.task_id)}
					<li class="prep-card" data-task-id={task.task_id} data-task-version={task.version}>
						<div class="prep-card-heading"><h3>{task.product}</h3><span class={{ pending: task.state === "pending", progress: task.state === "in_progress", prepared: task.state === "prepared" }}>{stateLabel(task.state)}</span></div>
						<p class="prep-detail"><strong>Cantidad:</strong> {task.quantity} · {stepLabel(task.step_code)}</p>
						{#if task.options.length}<p class="prep-detail"><strong>Opciones:</strong> {task.options.map(option => `${option.group_name}: ${option.option_name}`).join(" · ")}</p>{/if}
						<p class="prep-detail"><strong>Modalidad:</strong> {modalityLabel(task.modality)}{#if task.table} · <strong>Mesa:</strong> {task.table}{/if}</p>
						<p class="prep-time">Registrada {createdLabel(task.created_at)}</p>
						{#if taskIntentOther(task.task_id)}
							<p class="prep-alert" role="status">Esta tarea tiene una intención de otra identidad; sus datos se mantienen ocultos.</p>
						{:else if taskIntent(task.task_id)}
				<div class="prep-pending" role="status"><p>{taskIntent(task.task_id)?.disposition === "version_conflict" ? "La tarea se actualizó en otro dispositivo. Este cambio no se aplicó. Actualiza la cola antes de intentarlo otra vez." : "No pudimos confirmar si el cambio se guardó. Consulta el resultado antes de volver a intentarlo."}</p>
								<div class="prep-actions">
						{#if taskIntent(task.task_id)?.disposition === "version_conflict"}
										<button type="button" class="prep-button secondary" onclick={() => void discardConflict(task.task_id)} disabled={busy}>Revisar tarea actualizada</button>
									{:else}
										<button type="button" class="prep-button secondary" onclick={() => void reconcile(task.task_id)} disabled={busy || !online || !networkAvailable || !authorizedToWork}>Consultar resultado</button>
						<button type="button" class="prep-button primary" onclick={() => void retrySameIntent(task.task_id)} disabled={busy || !online || !networkAvailable || !authorizedToWork}>Volver a enviar el mismo cambio</button>
									{/if}
								</div>
							</div>
						{:else if task.state === "pending"}
							<button type="button" class="prep-button primary" onclick={() => void transition(task, "in_progress")} disabled={!taskCanAct(task.task_id)}>Aceptar preparación</button>
						{:else if task.state === "in_progress"}
							<button type="button" class="prep-button primary" onclick={() => void transition(task, "prepared")} disabled={!taskCanAct(task.task_id)}>Marcar preparada</button>
						{:else}
							<p class="prep-terminal">Preparada · tarea cerrada</p>
						{/if}
					</li>
				{/each}
			</ul>
		{/if}
	{:else if ready}<p class="prep-empty">No tienes una estación activa asignada.</p>
	{:else}<p class="prep-empty">Abre el tablero con una sesión y permisos vigentes.</p>{/if}
</section>

<style>
	.prep-workspace{max-width:980px;margin:1.25rem auto;padding:clamp(1rem,3vw,1.5rem);border:1px solid #cbd5e1;border-radius:1rem;background:#fff;color:#172033}
	.prep-header{display:flex;align-items:center;justify-content:space-between;gap:1rem;flex-wrap:wrap}.prep-header h2{margin:0;font-size:1.45rem}.prep-header p{margin:.35rem 0 0;color:#475569}
	.prep-selector{display:grid;gap:.45rem;max-width:26rem;margin:1rem 0}.prep-selector label{font-weight:700}.prep-selector select{min-height:48px;border:1px solid #64748b;border-radius:.6rem;padding:.65rem .75rem;background:#fff;color:inherit;font:inherit}
	.prep-list{list-style:none;padding:0;margin:1rem 0;display:grid;grid-template-columns:repeat(auto-fit,minmax(min(100%,18rem),1fr));gap:.9rem}.prep-card{display:flex;flex-direction:column;align-items:flex-start;gap:.4rem;padding:1rem;border:1px solid #cbd5e1;border-radius:.85rem;background:#f8fafc}.prep-card-heading{display:flex;align-items:flex-start;justify-content:space-between;gap:.8rem;width:100%}.prep-card h3{margin:0;font-size:1.15rem}.prep-card p{margin:.2rem 0}.prep-detail{line-height:1.5}.prep-time{font-size:.9rem;color:#475569}.prep-card-heading span{padding:.25rem .55rem;border-radius:999px;font-size:.85rem;font-weight:700;white-space:nowrap}.pending{background:#fef3c7;color:#713f12}.progress{background:#dbeafe;color:#1e3a8a}.prepared{background:#dcfce7;color:#14532d}
	.prep-button{min-height:48px;padding:.7rem 1rem;border-radius:.65rem;border:2px solid transparent;font:inherit;font-weight:700;cursor:pointer}.prep-button:focus-visible,.prep-selector select:focus-visible{outline:3px solid #0f766e;outline-offset:2px}.prep-button:disabled{opacity:.55;cursor:not-allowed}.primary{background:#0f766e;color:white}.secondary{background:white;color:#164e63;border-color:#94a3b8}.prep-alert,.prep-pending{padding:.8rem 1rem;border-radius:.65rem;background:#fff7ed;border:1px solid #fdba74;color:#7c2d12}.prep-notice{padding:.8rem 1rem;border-radius:.65rem;background:#ecfdf5;border:1px solid #86efac;color:#14532d}.prep-empty{padding:1rem;border-radius:.6rem;background:#f1f5f9;color:#334155}.prep-terminal{font-weight:700;color:#166534;margin-top:.5rem!important}.prep-actions{display:flex;gap:.5rem;flex-wrap:wrap}
	@media(max-width:560px){.prep-header{align-items:stretch}.prep-header .prep-button{width:100%}.prep-card{padding:.85rem}.prep-card-heading{flex-wrap:wrap}}
	@media(prefers-reduced-motion:reduce){*{scroll-behavior:auto!important}}
</style>
