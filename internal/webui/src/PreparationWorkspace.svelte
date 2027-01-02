<script lang="ts">
	import { onDestroy, onMount } from "svelte";
	import {
		clearPendingPreparation, loadPendingPreparation, listPendingPreparations, markPendingPreparationConflict,
		savePendingPreparation, type OrdersClientContext, type PendingOrder,
	} from "./pending-orders";

	type Station = { id: string; code: string; name: string };
	type Task = {
		task_id: string; station_code: string; step_code: string; table?: string; modality: string;
		product: string; options: Array<{group_name:string;option_name:string}>; quantity: string; state: "pending" | "in_progress" | "prepared"; version: string; created_at: string;
	};
	type QueueLane = "active" | "pending" | "in_progress" | "prepared";
	type QueuePage = { tasks: Task[]; lane: QueueLane; total_count: string; pending_count: string; in_progress_count: string; prepared_count: string; page_size: number; has_more: boolean; next_cursor?: string };
	function readViewPreference(): { lane: QueueLane; page: number; focus: boolean; hadStationIndex: boolean } {
		if (typeof window === "undefined") return { lane: "active", page: 0, focus: false, hadStationIndex: false };
		try {
			const saved = JSON.parse(window.sessionStorage.getItem("pvd.preparation.view.v1") ?? "null");
			if (saved && ["active", "pending", "in_progress", "prepared"].includes(saved.lane) && Number.isSafeInteger(saved.page) && saved.page >= 0 && saved.page <= 1000) return { lane: saved.lane, page: saved.page, focus: saved.focus === true, hadStationIndex: Number.isSafeInteger(saved.stationIndex) };
		} catch { /* A view preference is optional; start at the active lane. */ }
		return { lane: "active", page: 0, focus: false, hadStationIndex: false };
	}
	const initialView = readViewPreference();
	let { csrf, context, permissions, online, onLogout }: { csrf: string; context: OrdersClientContext | null; permissions: string[]; online: boolean; onLogout: () => void } = $props();
	let stations = $state<Station[]>([]);
	let selectedStation = $state("");
	let tasks = $state<Task[]>([]);
	let queueLane = $state<QueueLane>(initialView.lane);
	let pageIndex = $state(initialView.page);
	let stationSelectionRequired = $state(false);
	let queueCursor = $state("");
	let queueNextCursor = $state("");
	let previousCursors = $state<string[]>([]);
	let queueCounts = $state({ pending: "0", in_progress: "0", prepared: "0" });
	let queueTotal = $state("0");
	let queueHasMore = $state(false);
	const queueLanes: QueueLane[] = ["active", "pending", "in_progress", "prepared"];
	let busy = $state(false);
	let refreshActive = $state(false);
	let writeBusy = $state(false);
	let ready = $state(false);
	let networkAvailable = $state(typeof navigator === "undefined" || navigator.onLine);
	let pendingByTask = $state.raw<Record<string, PendingOrder>>({});
	let pendingOtherByTask = $state<Record<string, boolean>>({});
	let unassignedPendingByTask = $state.raw<Record<string, PendingOrder>>({});
	let offPagePending = $state<string[]>([]);
	let notice = $state("");
	let error = $state("");
	let requestSequence = 0;
	let busyOwner = 0;
	let writeBusyOwner = 0;
	let refreshFlight: Promise<"updated" | "unavailable" | "denied" | "superseded"> | null = null;
	let refreshTrailing = false;
	let refreshTrailingPromise: Promise<"updated" | "unavailable" | "denied" | "superseded"> | null = null;
	let resolveRefreshTrailing: ((result: "updated" | "unavailable" | "denied" | "superseded") => void) | null = null;
	let activeReadController: AbortController | null = null;
	let accessSignature: string | null = null;
	let mounted = true;
	let focusMode = $state(initialView.focus);
	let workspaceElement: HTMLElement;
	let lastUpdatedAt = $state(0);
	let browserFullscreen = $state(false);
	function saveViewPreference(): void {
		try { window.sessionStorage.setItem("pvd.preparation.view.v1", JSON.stringify({ lane: queueLane, page: pageIndex, focus: focusMode })); } catch { /* Queue cursors and protected task data are never stored here. */ }
	}
	function stationPreferenceKey(session: Session): string { return `pvd.preparation.station.v1:${encodeURIComponent(session.actor_id)}:${encodeURIComponent(session.installation_id)}`; }
	function readStationPreference(session: Session): string {
		try { return window.localStorage.getItem(stationPreferenceKey(session)) ?? ""; } catch { return ""; }
	}
	function writeStationPreference(session: Session, stationID: string): void {
		try { window.localStorage.setItem(stationPreferenceKey(session), stationID); } catch { /* Preference storage never grants access; the server still validates the station. */ }
	}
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
	function releaseWriteLock(sequence: number): void {
		if (writeBusyOwner === sequence) { writeBusyOwner = 0; writeBusy = false; }
	}
	function beginRead(): AbortController {
		activeReadController?.abort();
		const controller = new AbortController();
		activeReadController = controller;
		return controller;
	}
	function endRead(controller: AbortController): void {
		if (activeReadController === controller) activeReadController = null;
	}
	function clearQueuePreservingStation(): void {
		requestSequence++;
		busyOwner = 0;
		writeBusyOwner = 0;
		busy = false;
		writeBusy = false;
		tasks = [];
		pendingByTask = {};
		pendingOtherByTask = {};
		unassignedPendingByTask = {};
		offPagePending = [];
		queueCursor = "";
		queueNextCursor = "";
		previousCursors = [];
		queueCounts = { pending: "0", in_progress: "0", prepared: "0" };
		queueTotal = "0";
		queueHasMore = false;
		ready = false;
	}
	function clearProtected(): void {
		refreshTrailing = false;
		activeReadController?.abort();
		activeReadController = null;
		clearQueuePreservingStation();
		stations = [];
		selectedStation = "";
		stationSelectionRequired = false;
	}
	function denyCurrentAccess(status: number): void {
		clearProtected();
		notice = "";
		error = status === 401
			? "La sesión caducó. Se ocultaron las tareas. Inicia sesión de nuevo."
			: "Ya no puedes acceder a esta estación. Se ocultaron sus datos. Consulta con la persona administradora.";
	}
	function isAccessDenied(status: number): boolean { return status === 401 || status === 403 || status === 404; }
	function laneCount(lane: QueueLane): string { return lane === "active" ? String(Number(queueCounts.pending) + Number(queueCounts.in_progress)) : queueCounts[lane]; }
	function laneLabel(lane: QueueLane): string { return ({ active: "Activas", pending: "Pendientes", in_progress: "En preparación", prepared: "Preparadas" } as const)[lane]; }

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
	function validQueuePage(value: unknown, lane: QueueLane): value is QueuePage {
		if (!isRecord(value) || !validTasks(value) || value.tasks.length > 50) return false;
		const page = value as unknown as QueuePage;
		return page.lane === lane && typeof page.total_count === "string" && /^(0|[1-9][0-9]*)$/.test(page.total_count) &&
			typeof page.pending_count === "string" && /^(0|[1-9][0-9]*)$/.test(page.pending_count) && typeof page.in_progress_count === "string" && /^(0|[1-9][0-9]*)$/.test(page.in_progress_count) &&
			typeof page.prepared_count === "string" && /^(0|[1-9][0-9]*)$/.test(page.prepared_count) && Number.isInteger(page.page_size) && page.page_size === 50 && typeof page.has_more === "boolean" &&
			(!page.has_more || (typeof page.next_cursor === "string" && page.next_cursor.length > 0));
	}
	function isRecord(value: unknown): value is Record<string, unknown> { return !!value && typeof value === "object" && !Array.isArray(value); }

	function taskIntent(taskID: string): PendingOrder | null { return pendingByTask[taskID] ?? null; }
	function taskIntentOther(taskID: string): boolean { return pendingOtherByTask[taskID] ?? false; }
	function taskCanAct(taskID: string): boolean { return canAct && !taskIntent(taskID) && !taskIntentOther(taskID); }
	async function readPending(session: Session, items: Task[], sequence?: number): Promise<void> {
		const own: Record<string, PendingOrder> = {};
		const other: Record<string, boolean> = {};
		const unassigned: Record<string, PendingOrder> = {};
		const all = await listPendingPreparations(session.actor_id, session.installation_id);
		if (!stillCurrent(session, sequence)) return;
		for (const { task_id, entry } of all) {
			if (!entry.preparation_station_id) { unassigned[task_id] = entry; continue; }
			if (entry.preparation_station_id === selectedStation) own[task_id] = entry;
		}
		for (const task of items) {
			const entry = await loadPendingPreparation(task.task_id);
			if (!stillCurrent(session, sequence)) return;
			if (entry && owns(entry, session) && !entry.preparation_station_id) unassigned[task.task_id] = entry;
			else if (entry && owns(entry, session) && entry.preparation_station_id === selectedStation) own[task.task_id] = entry;
			else if (entry) other[task.task_id] = true;
		}
		pendingByTask = own;
		unassignedPendingByTask = unassigned;
		pendingOtherByTask = { ...other, ...Object.fromEntries(Object.keys(unassigned).map(taskID => [taskID, true])) };
		const visible = new Set(items.map(task => task.task_id));
		offPagePending = Object.keys(own).filter(taskID => !visible.has(taskID));
	}

	function refresh(): Promise<"updated" | "unavailable" | "denied" | "superseded"> {
		if (refreshFlight) {
			refreshTrailing = true;
			refreshTrailingPromise ??= new Promise(resolve => { resolveRefreshTrailing = resolve; });
			return refreshTrailingPromise;
		}
		const flight = performRefresh();
		refreshFlight = flight;
		refreshActive = true;
		void flight.then(result => {
			if (refreshFlight !== flight) return;
			refreshFlight = null;
			refreshActive = false;
			const resolveTrailing = resolveRefreshTrailing;
			refreshTrailingPromise = null;
			resolveRefreshTrailing = null;
			const shouldRunTrailing = refreshTrailing && result !== "denied" && mounted && !!currentSession() && authorizedToRead;
			refreshTrailing = false;
			if (shouldRunTrailing && resolveTrailing) void refresh().then(resolveTrailing);
			else resolveTrailing?.(result);
		}, () => {
			if (refreshFlight !== flight) return;
			refreshFlight = null;
			refreshActive = false;
			refreshTrailing = false;
			const resolveTrailing = resolveRefreshTrailing;
			refreshTrailingPromise = null;
			resolveRefreshTrailing = null;
			resolveTrailing?.("unavailable");
		});
		return flight;
	}

	async function performRefresh(): Promise<"updated" | "unavailable" | "denied" | "superseded"> {
		const session = currentSession();
		if (!session || !authorizedToRead) {
			clearProtected();
			if (online && networkAvailable && !authorizedToRead) error = "No tienes permiso vigente para consultar una estación.";
			return "denied";
		}
		const sequence = ++requestSequence;
		const controller = beginRead();
		busyOwner = sequence;
		busy = true;
		let stationListReady = false;
		error = "";
		notice = "";
		try {
			const response = await fetch("/api/preparation/stations", { credentials: "same-origin", cache: "no-store", headers: { "X-CSRF-Token": session.csrf }, signal: AbortSignal.any([controller.signal, AbortSignal.timeout(8000)]) });
			if (!stillCurrent(session, sequence)) return "superseded";
			if (isAccessDenied(response.status)) { denyCurrentAccess(response.status); return "denied"; }
			if (!response.ok) throw new Error("No se pudo actualizar el tablero. Comprueba la conexión e inténtalo de nuevo.");
			const payload: unknown = await response.json();
			if (!stillCurrent(session, sequence)) return "superseded";
			if (!validStations(payload)) throw new Error("La lista de estaciones no es válida.");
			stations = payload.stations;
			stationListReady = true;
			if (stationSelectionRequired && !selectedStation) {
				ready = true;
				tasks = [];
				queueTotal = "0";
				return "updated";
			}
			const preferredStation = selectedStation || readStationPreference(session);
			if (preferredStation && stations.some(station => station.id === preferredStation)) {
				selectedStation = preferredStation;
				stationSelectionRequired = false;
			} else if (preferredStation) {
				selectedStation = "";
				stationSelectionRequired = true;
				notice = "La estación seleccionada ya no está disponible. Elige otra estación para continuar.";
				queueCursor = "";
				previousCursors = [];
				pageIndex = 0;
				tasks = [];
				ready = true;
				return "updated";
			} else if (stations.length === 1 && !initialView.hadStationIndex) {
				selectedStation = stations[0].id;
				writeStationPreference(session, selectedStation);
				stationSelectionRequired = false;
			} else if (!initialView.hadStationIndex && stations.length > 1 && !readStationPreference(session)) {
				selectedStation = stations[0].id;
				writeStationPreference(session, selectedStation);
				stationSelectionRequired = false;
			} else {
				selectedStation = "";
				stationSelectionRequired = stations.length > 1;
				ready = true;
				return "updated";
			}
			if (!selectedStation) { tasks = []; ready = true; return "updated"; }
			const queueResult = await loadQueue(session, sequence, selectedStation, queueLane, queueCursor, controller.signal);
			if (queueResult !== "updated") return queueResult;
			if (!queueCursor && pageIndex > 0) {
				let restoreFailed = false;
				for (let index = 0; index < pageIndex; index++) {
					if (!queueHasMore || !queueNextCursor) { restoreFailed = true; break; }
					previousCursors = [...previousCursors, queueCursor];
					queueCursor = queueNextCursor;
					const restored = await loadQueue(session, sequence, selectedStation, queueLane, queueCursor, controller.signal);
					if (restored !== "updated") return restored;
				}
				if (restoreFailed) {
					pageIndex = 0; queueCursor = ""; previousCursors = []; queueNextCursor = ""; saveViewPreference();
					notice = "La lista cambió y esa página ya no está disponible. Se abrió la primera página.";
					const firstPage = await loadQueue(session, sequence, selectedStation, queueLane, "", controller.signal);
					if (firstPage !== "updated") return firstPage;
				}
			}
			if (pageIndex > 0 && tasks.length === 0 && Number(queueTotal) > 0) {
				pageIndex = 0; queueCursor = ""; queueNextCursor = ""; previousCursors = []; saveViewPreference();
				notice = "La lista cambió y esa página quedó vacía. Se abrió la primera página.";
				const firstPage = await loadQueue(session, sequence, selectedStation, queueLane, "", controller.signal);
				if (firstPage !== "updated") return firstPage;
			}
			if (!stillCurrent(session, sequence)) return "superseded";
			await readPending(session, tasks, sequence);
			return stillCurrent(session, sequence) ? "updated" : "superseded";
		} catch (cause) {
			const current = stillCurrent(session, sequence);
			if (current) {
				if (stationListReady) clearQueuePreservingStation(); else clearProtected();
				error = cause instanceof Error ? cause.message : "No se pudo consultar la estación. El tablero se ocultó.";
			}
			return current ? "unavailable" : "superseded";
		} finally { endRead(controller); if (busyOwner === sequence) { busyOwner = 0; busy = false; } }
	}

	async function loadQueue(session: Session, sequence: number, stationID: string, lane: QueueLane, cursor: string, ownerSignal?: AbortSignal): Promise<"updated" | "denied" | "superseded"> {
		const params = new URLSearchParams({ station_id: stationID, lane });
		if (cursor) params.set("cursor", cursor);
		const signal = ownerSignal ? AbortSignal.any([ownerSignal, AbortSignal.timeout(8000)]) : AbortSignal.timeout(8000);
		const response = await fetch(`/api/preparation/queue?${params}`, { credentials: "same-origin", cache: "no-store", headers: { "X-CSRF-Token": session.csrf }, signal });
		if (!stillCurrent(session, sequence)) return "superseded";
		if (isAccessDenied(response.status)) { denyCurrentAccess(response.status); return "denied"; }
		if (!response.ok) throw new Error("No se pudo cargar la cola. Comprueba la conexión e inténtalo de nuevo.");
		const payload: unknown = await response.json();
		if (!stillCurrent(session, sequence)) return "superseded";
		if (!validQueuePage(payload, lane)) throw new Error("La cola de tareas no es válida.");
		tasks = payload.tasks;
		queueCounts = { pending: payload.pending_count, in_progress: payload.in_progress_count, prepared: payload.prepared_count };
		queueTotal = payload.total_count;
		queueHasMore = payload.has_more;
		queueNextCursor = payload.next_cursor ?? "";
		lastUpdatedAt = Date.now();
		ready = true;
		return "updated";
	}

	async function chooseStation(event: Event): Promise<void> {
		const next = (event.currentTarget as HTMLSelectElement).value;
		if (!stations.some(station => station.id === next)) return;
		selectedStation = next;
		stationSelectionRequired = false;
		const session = currentSession();
		if (session) writeStationPreference(session, next);
		tasks = [];
		pageIndex = 0;
		saveViewPreference();
		queueCursor = "";
		queueNextCursor = "";
		previousCursors = [];
		ready = false;
		const selectedSession = currentSession();
		if (!selectedSession) return;
		const sequence = ++requestSequence;
		const controller = beginRead();
		busy = true;
		busyOwner = sequence;
		error = "";
		try { const result = await loadQueue(selectedSession, sequence, next, queueLane, "", controller.signal); if (result !== "updated" || !stillCurrent(selectedSession, sequence)) return; await readPending(selectedSession, tasks, sequence); }
		catch (cause) { if (stillCurrent(selectedSession, sequence)) { clearQueuePreservingStation(); error = cause instanceof Error ? cause.message : "No se pudo consultar la estación."; } }
		finally { endRead(controller); if (busyOwner === sequence) { busyOwner = 0; busy = false; writeBusy = false; } }
	}

	async function chooseLane(next: QueueLane): Promise<void> {
		if (next === queueLane || busy || !activeStation) return;
		queueLane = next;
		pageIndex = 0;
		saveViewPreference();
		queueCursor = "";
		queueNextCursor = "";
		previousCursors = [];
		tasks = [];
		ready = false;
		const session = currentSession();
		if (!session) return;
		const sequence = ++requestSequence;
		const controller = beginRead();
		busy = true;
		busyOwner = sequence;
		error = "";
		try { const result = await loadQueue(session, sequence, selectedStation, next, "", controller.signal); if (result === "updated" && stillCurrent(session, sequence)) await readPending(session, tasks, sequence); }
		catch (cause) { if (stillCurrent(session, sequence)) { clearQueuePreservingStation(); error = cause instanceof Error ? cause.message : "No se pudo cargar la lista."; } }
		finally { endRead(controller); if (busyOwner === sequence) { busyOwner = 0; busy = false; } }
	}

	async function movePage(direction: "next" | "previous"): Promise<void> {
		if (busy || !activeStation || (direction === "next" && !queueHasMore) || (direction === "previous" && previousCursors.length === 0)) return;
		const nextCursor = direction === "next" ? queueNextCursor : previousCursors[previousCursors.length - 1] ?? "";
		if (direction === "next") previousCursors = [...previousCursors, queueCursor];
		else previousCursors = previousCursors.slice(0, -1);
		queueCursor = nextCursor;
		tasks = [];
		ready = false;
		const session = currentSession();
		if (!session) return;
		const sequence = ++requestSequence;
		const controller = beginRead();
		busy = true;
		busyOwner = sequence;
		try { const result = await loadQueue(session, sequence, selectedStation, queueLane, nextCursor, controller.signal); if (result === "updated" && stillCurrent(session, sequence)) { pageIndex = direction === "next" ? pageIndex + 1 : Math.max(0, pageIndex - 1); saveViewPreference(); await readPending(session, tasks, sequence); } }
		catch (cause) { if (stillCurrent(session, sequence)) { clearQueuePreservingStation(); error = cause instanceof Error ? cause.message : "No se pudo abrir la página."; } }
		finally { endRead(controller); if (busyOwner === sequence) { busyOwner = 0; busy = false; } }
	}

	function afterConfirmedChange(result: "updated" | "unavailable" | "denied" | "superseded", successText: string): void {
		if (result === "updated") notice = successText;
		else if (result === "unavailable") { notice = ""; error = "El cambio se guardó, pero no pudimos actualizar el tablero. Actualiza el tablero para ver los datos."; }
	}
	async function transition(task: Task, nextState: "in_progress" | "prepared"): Promise<void> {
		const session = currentSession();
		if (!session || !activeStation || !taskCanAct(task.task_id)) { error = "La sesión, conexión o autorización no está disponible."; return; }
		const sequence = ++requestSequence;
		busyOwner = sequence;
		busy = true;
		writeBusy = true;
		writeBusyOwner = sequence;
		error = "";
		notice = "";
		try {
			await readPending(session, tasks, sequence);
			if (!stillCurrent(session, sequence)) return;
			if (taskIntent(task.task_id) || taskIntentOther(task.task_id)) throw new Error("Esta tarea tiene una intención pendiente. Comprueba el resultado antes de continuar.");
			if (!authorizedToWork) throw new Error("No tienes permiso vigente para cambiar el estado.");
			const entry: PendingOrder = { actor_id: session.actor_id, installation_id: session.installation_id, preparation_station_id: selectedStation, body: {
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
				return;
			}
			if (isAccessDenied(response.status)) {
				if (!entry.preparation_station_id && response.status === 404) {
					const stationResponse = await fetch("/api/preparation/stations", { credentials: "same-origin", cache: "no-store", headers: { "X-CSRF-Token": session.csrf }, signal: AbortSignal.timeout(8000) });
					if (!stillCurrent(session, sequence)) return;
					if (isAccessDenied(stationResponse.status)) { denyCurrentAccess(stationResponse.status); return; }
					if (!stationResponse.ok) { clearProtected(); error = "No pudimos comprobar el acceso a la estación. Actualiza el tablero antes de continuar."; return; }
					const stationPayload: unknown = await stationResponse.json();
					if (!stillCurrent(session, sequence)) return;
					if (!validStations(stationPayload) || !stationPayload.stations.some(station => station.id === selectedStation)) { denyCurrentAccess(404); return; }
					notice = "No pudimos consultar este cambio en la estación elegida. Elige la estación donde iniciaste el cambio.";
					return;
				}
				denyCurrentAccess(response.status); return;
			}
			if (!response.ok) {
				throw new Error("No pudimos confirmar si el cambio se guardó. Consulta el resultado antes de volver a intentarlo.");
			}
			await response.json();
			if (!stillCurrent(session, sequence)) return;
			await clearPendingPreparation(task.task_id, entry);
			const remaining = { ...pendingByTask }; delete remaining[task.task_id]; pendingByTask = remaining;
			releaseWriteLock(sequence);
			const result = await refresh();
			afterConfirmedChange(result, nextState === "in_progress" ? "La tarea pasó a preparación." : "La tarea quedó preparada.");
		} catch (cause) { if (stillCurrent(session, sequence)) error = cause instanceof Error ? cause.message : "Resultado incierto; no se reintentó."; }
		finally { if (busyOwner === sequence) { busyOwner = 0; busy = false; } if (writeBusyOwner === sequence) { writeBusyOwner = 0; writeBusy = false; } }
	}

	async function reconcile(taskID: string): Promise<void> {
		const session = currentSession();
		const entry = taskIntent(taskID) ?? unassignedPendingByTask[taskID];
		if (!session || !activeStation || !entry || !owns(entry, session) || !authorizedToWork || busy) return;
		const sequence = ++requestSequence;
		busyOwner = sequence;
		busy = true;
		error = "";
		try {
			const response = await fetch(`/api/orders/reconcile?station_id=${encodeURIComponent(selectedStation)}`, { method: "POST", credentials: "same-origin", cache: "no-store", signal: AbortSignal.timeout(8000), headers: { "Content-Type": "application/json", "X-CSRF-Token": session.csrf }, body: JSON.stringify(entry.body) });
			if (!stillCurrent(session, sequence)) return;
			if (!entry.preparation_station_id && response.status === 404) {
				const stationResponse = await fetch("/api/preparation/stations", { credentials: "same-origin", cache: "no-store", headers: { "X-CSRF-Token": session.csrf }, signal: AbortSignal.timeout(8000) });
				if (!stillCurrent(session, sequence)) return;
				if (isAccessDenied(stationResponse.status)) { denyCurrentAccess(stationResponse.status); return; }
				if (!stationResponse.ok) { clearProtected(); error = "No pudimos comprobar el acceso a la estación. Actualiza el tablero antes de continuar."; return; }
				const stationPayload: unknown = await stationResponse.json();
				if (!stillCurrent(session, sequence)) return;
				if (!validStations(stationPayload) || !stationPayload.stations.some(station => station.id === selectedStation)) { denyCurrentAccess(404); return; }
				notice = "No pudimos consultar este cambio en la estación elegida. Elige la estación donde iniciaste el cambio.";
				return;
			}
			if (isAccessDenied(response.status)) { denyCurrentAccess(response.status); return; }
			if (!response.ok) throw new Error("No se pudo consultar el resultado. El cambio podría seguir en curso.");
			const body: unknown = await response.json();
			if (!stillCurrent(session, sequence)) return;
			if (!isRecord(body) || typeof body.confirmed !== "boolean") throw new Error("No se pudo validar la respuesta de reconciliación.");
			if (!body.confirmed) { notice = "Todavía no encontramos una confirmación. El cambio podría seguir en curso; consulta de nuevo antes de volver a enviarlo."; return; }
			await clearPendingPreparation(taskID, entry);
			if (!stillCurrent(session, sequence)) return;
			const remaining = { ...pendingByTask }; delete remaining[taskID]; pendingByTask = remaining;
			const unassignedRemaining = { ...unassignedPendingByTask }; delete unassignedRemaining[taskID]; unassignedPendingByTask = unassignedRemaining;
			releaseWriteLock(sequence);
			const result = await refresh();
			afterConfirmedChange(result, "El cambio se guardó.");
		} catch (cause) { if (stillCurrent(session, sequence)) error = cause instanceof Error ? cause.message : "No se pudo reconciliar."; }
		finally { if (busyOwner === sequence) { busyOwner = 0; busy = false; } }
	}

	async function retrySameIntent(taskID: string): Promise<void> {
		const session = currentSession();
		const entry = taskIntent(taskID);
		if (!session || !entry || !owns(entry, session) || !authorizedToWork || entry.disposition === "version_conflict" || busy) return;
		const sequence = ++requestSequence;
		busyOwner = sequence; busy = true; writeBusy = true; writeBusyOwner = sequence; error = "";
		try {
			const response = await fetch("/api/orders/mutations", { method: "POST", credentials: "same-origin", cache: "no-store", signal: AbortSignal.timeout(8000), headers: { "Content-Type": "application/json", "X-CSRF-Token": session.csrf }, body: JSON.stringify(entry.body) });
			if (!stillCurrent(session, sequence)) return;
			if (response.status === 409) {
				await markPendingPreparationConflict(taskID, entry);
				await refresh();
				return;
			}
			if (isAccessDenied(response.status)) { denyCurrentAccess(response.status); return; }
			if (!response.ok) throw new Error("No pudimos confirmar si el cambio se guardó. Consulta el resultado antes de volver a intentarlo.");
			await response.json();
			if (!stillCurrent(session, sequence)) return;
			await clearPendingPreparation(taskID, entry);
			const remaining = { ...pendingByTask }; delete remaining[taskID]; pendingByTask = remaining;
			releaseWriteLock(sequence);
			const result = await refresh();
			afterConfirmedChange(result, "El cambio se guardó.");
		} catch (cause) { if (stillCurrent(session, sequence)) error = cause instanceof Error ? cause.message : "No se pudo recuperar la intención."; }
		finally { if (busyOwner === sequence) { busyOwner = 0; busy = false; } if (writeBusyOwner === sequence) { writeBusyOwner = 0; writeBusy = false; } }
	}

	async function discardConflict(taskID: string): Promise<void> {
		const session = currentSession();
		const entry = taskIntent(taskID);
		if (!session || !entry || entry.disposition !== "version_conflict" || !owns(entry, session) || busy) return;
		const sequence = ++requestSequence;
		busyOwner = sequence;
		busy = true;
		writeBusy = true;
		writeBusyOwner = sequence;
		try {
			if (await clearPendingPreparation(taskID, entry) && stillCurrent(session, sequence)) {
				const remaining = { ...pendingByTask }; delete remaining[taskID]; pendingByTask = remaining;
				releaseWriteLock(sequence);
				const result = await refresh();
				if (result === "updated") notice = "Revisa la tarea actual antes de continuar.";
			}
		} catch { if (stillCurrent(session, sequence)) error = "No se pudo retirar el conflicto."; }
		finally { if (busyOwner === sequence) { busyOwner = 0; busy = false; } if (writeBusyOwner === sequence) { writeBusyOwner = 0; writeBusy = false; } }
	}

	function modalityLabel(value: string): string {
		return ({ dine_in: "En mesa", takeaway: "Para llevar", counter: "Mostrador", delivery: "Entrega", preorder: "Pedido anticipado" } as Record<string, string>)[value] ?? "Modalidad registrada";
	}
	function stateLabel(value: Task["state"]): string { return value === "pending" ? "Pendiente" : value === "in_progress" ? "En preparación" : "Preparado"; }
	function stepLabel(value: string): string { return ({ cook: "Preparación", plate: "Emplatado", pour: "Bebidas", shared: "Trabajo compartido" } as Record<string, string>)[value] ?? "Tarea de estación"; }
	function createdLabel(value: string): string { return new Intl.DateTimeFormat("es-MX", { dateStyle: "short", timeStyle: "short" }).format(new Date(value)); }
	function revalidateOnFocus(): void { if (!writeBusy && (!busy || refreshFlight)) void refresh(); }
	function clearOnVisibilityChange(): void { if (document.visibilityState === "visible") { if (!writeBusy && (!busy || refreshFlight)) void refresh(); } else clearProtected(); }
	function updateConnection(): void { networkAvailable = navigator.onLine; if (!networkAvailable) clearProtected(); else void refresh(); }
	function toggleFocusMode(): void { if (focusMode && browserFullscreen) { void leaveBrowserFullscreen(); return; } focusMode = !focusMode; saveViewPreference(); }
	async function enterBrowserFullscreen(): Promise<void> {
		if (!workspaceElement?.requestFullscreen) { notice = "La pantalla completa del navegador no está disponible. El modo de enfoque sigue activo."; focusMode = true; return; }
		try { await workspaceElement.requestFullscreen(); focusMode = true; saveViewPreference(); }
		catch { notice = "El navegador no permitió la pantalla completa. Puedes seguir usando el modo de enfoque."; focusMode = true; saveViewPreference(); }
	}
	async function leaveBrowserFullscreen(): Promise<void> {
		if (document.fullscreenElement && document.exitFullscreen) {
			try { await document.exitFullscreen(); } catch { /* Keep the in-app exit available. */ }
		}
		focusMode = false; saveViewPreference();
	}
	function noteFullscreenChange(): void { browserFullscreen = document.fullscreenElement === workspaceElement; if (!document.fullscreenElement) { focusMode = false; saveViewPreference(); } }
	onMount(() => {
		window.addEventListener("focus", revalidateOnFocus);
		document.addEventListener("visibilitychange", clearOnVisibilityChange);
		window.addEventListener("online", updateConnection);
		window.addEventListener("offline", updateConnection);
		document.addEventListener("fullscreenchange", noteFullscreenChange);
		const refreshTimer = window.setInterval(() => {
			if (document.visibilityState === "visible" && !writeBusy && (!busy || refreshFlight) && authorizedToRead && currentSession()) void refresh();
		}, 5000);
		return () => {
			mounted = false;
			window.removeEventListener("focus", revalidateOnFocus);
			document.removeEventListener("visibilitychange", clearOnVisibilityChange);
			window.removeEventListener("online", updateConnection);
			window.removeEventListener("offline", updateConnection);
			document.removeEventListener("fullscreenchange", noteFullscreenChange);
			window.clearInterval(refreshTimer);
		};
	});

	$effect(() => {
		const key = context ? `${context.actor_id}:${context.installation_id}:${csrf}` : "";
		const readable = permissions.includes("orders.preparation.read");
		const signature = JSON.stringify([key, online, networkAvailable, readable, permissions.includes("orders.preparation.work")]);
		if (signature === accessSignature) return;
		const prior = accessSignature;
		accessSignature = signature;
		if (prior !== null && prior !== signature) clearProtected();
		if (online && networkAvailable && key && readable) void refresh();
		else {
			clearProtected();
			if (online && networkAvailable && key && !readable) error = "No tienes permiso vigente para consultar una estación.";
		}
	});

	onDestroy(() => { mounted = false; requestSequence++; if (typeof document !== "undefined" && document.fullscreenElement === workspaceElement && document.exitFullscreen) void document.exitFullscreen().catch(() => {}); clearProtected(); });
</script>

<section bind:this={workspaceElement} class={focusMode ? "prep-workspace prep-focus" : "prep-workspace"} aria-labelledby="prep-title">
	<header class="prep-header">
		<div><h2 id="prep-title">Pedidos de estación</h2><p>{#if activeStation}{activeStation.name}{:else}Estación no disponible{/if}{#if lastUpdatedAt} · Actualizado {new Intl.DateTimeFormat("es-MX", { timeStyle: "short" }).format(new Date(lastUpdatedAt))}{/if}</p></div>
		<div class="prep-header-actions">
			<button type="button" class="prep-button secondary" aria-pressed={focusMode} onclick={toggleFocusMode}>{focusMode ? "Salir del enfoque" : "Enfocar pedidos"}</button>
			{#if focusMode}<button type="button" class="prep-button secondary prep-fullscreen" onclick={() => void enterBrowserFullscreen()}>Pantalla completa</button>{/if}
			{#if browserFullscreen}<button type="button" class="prep-button secondary" onclick={() => void leaveBrowserFullscreen()}>Salir de pantalla completa</button>{/if}
			<button type="button" class="prep-button secondary" onclick={() => void refresh()} disabled={writeBusy || (busy && !refreshActive) || !online || !networkAvailable || !authorizedToRead}>Actualizar tablero</button>
			{#if focusMode}<button type="button" class="prep-button secondary" onclick={onLogout}>Cerrar sesión</button>{/if}
		</div>
	</header>
	<p class="prep-connectivity" role="status">{#if !online || !networkAvailable}Sin conexión · tareas ocultas{:else if busy}Actualizando tablero…{:else}Conexión activa{/if}</p>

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
				{#if !selectedStation}<option value="">Elige una estación</option>{/if}
				{#each stations as station (station.id)}<option value={station.id}>{station.name}</option>{/each}
			</select>
		</div>
		{#if stationSelectionRequired}<p class="prep-alert" role="status">La estación anterior ya no está disponible. Elige una estación para continuar.</p>{/if}
		{#if !selectedStation}<p class="prep-empty">Elige una estación autorizada para consultar sus tareas.</p>{/if}
		{#if Object.keys(unassignedPendingByTask).length > 0}
			<aside class="prep-pending" aria-label="Cambios anteriores por consultar">
				<p>Hay un cambio anterior que no tiene estación identificada. Elige la estación donde lo iniciaste y consulta su resultado; no se volverá a enviar automáticamente.</p>
				<div class="prep-actions">
					{#each Object.keys(unassignedPendingByTask) as taskID, index (taskID)}
						<button type="button" class="prep-button secondary" onclick={() => void reconcile(taskID)} disabled={busy || !online || !networkAvailable || !authorizedToWork || !activeStation}>Consultar cambio anterior {index + 1}</button>
					{/each}
				</div>
			</aside>
		{/if}
		{#if selectedStation}
		<nav class="prep-lanes" aria-label="Filtrar tareas por estado">
			{#each queueLanes as lane (lane)}
				<button type="button" class="prep-lane" aria-pressed={queueLane === lane} onclick={() => void chooseLane(lane)} disabled={busy || !online || !networkAvailable}>{laneLabel(lane)} <span>{laneCount(lane)}</span></button>
			{/each}
		</nav>
		{#if offPagePending.length > 0}
			<aside class="prep-pending" aria-label="Cambios pendientes de consulta">
				<p>Hay {offPagePending.length} cambio{offPagePending.length === 1 ? "" : "s"} guardado{offPagePending.length === 1 ? "" : "s"} que no aparece{offPagePending.length === 1 ? "" : "n"} en esta página. Consultar no vuelve a enviar el cambio.</p>
				<div class="prep-actions">
					{#each offPagePending as taskID, index (taskID)}
						<button type="button" class="prep-button secondary" onclick={() => void reconcile(taskID)} disabled={busy || !online || !networkAvailable || !authorizedToWork}>Consultar cambio guardado {index + 1}</button>
					{/each}
				</div>
			</aside>
		{/if}
		{#if busy && !ready}<p class="prep-empty" aria-live="polite">Actualizando estación…</p>
		{:else if tasks.length === 0}<p class="prep-empty">No hay tareas en esta lista.</p>
		{:else}
			<p class="prep-page-summary" aria-live="polite">Página {previousCursors.length + 1} · {tasks.length} de {queueTotal} tareas {queueLane === "active" ? "activas" : laneLabel(queueLane).toLowerCase()}</p>
			<ul class="prep-list" aria-label="Tareas de la estación">
				{#each tasks as task (task.task_id)}
					<li class="prep-card" data-task-id={task.task_id} data-task-version={task.version}>
						<div class="prep-card-heading"><h3>{task.product}</h3><span class={{ pending: task.state === "pending", progress: task.state === "in_progress", prepared: task.state === "prepared" }}>{stateLabel(task.state)}</span></div>
						<p class="prep-detail"><strong>Cantidad:</strong> {task.quantity} · {stepLabel(task.step_code)}</p>
						{#if task.options.length}<p class="prep-detail"><strong>Opciones:</strong> {task.options.map(option => `${option.group_name}: ${option.option_name}`).join(" · ")}</p>{/if}
						<p class="prep-detail"><strong>Modalidad:</strong> {modalityLabel(task.modality)}{#if task.table} · <strong>Mesa:</strong> {task.table}{/if}</p>
						<p class="prep-time">Registrada {createdLabel(task.created_at)}</p>
						{#if unassignedPendingByTask[task.task_id]}
							<p class="prep-alert" role="status">Hay un cambio anterior sin estación identificada. Consulta su resultado antes de continuar.</p>
						{:else if taskIntentOther(task.task_id)}
							<p class="prep-alert" role="status">Esta tarea tiene una intención de otra identidad; sus datos se mantienen ocultos.</p>
						{:else if taskIntent(task.task_id)}
						<div class="prep-pending" role="status"><p>{taskIntent(task.task_id)?.disposition === "version_conflict" ? "La tarea se actualizó en otro dispositivo. Este cambio no se aplicó. Revisa la tarea antes de elegir otra acción." : "No pudimos confirmar si el cambio se guardó. Consulta el resultado antes de volver a intentarlo."}</p>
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
		{#if ready}
			<div class="prep-pagination" aria-label="Páginas de tareas">
				<button type="button" class="prep-button secondary" onclick={() => void movePage("previous")} disabled={busy || previousCursors.length === 0}>Página anterior</button>
				<button type="button" class="prep-button secondary" onclick={() => void movePage("next")} disabled={busy || !queueHasMore}>Más tareas</button>
			</div>
		{/if}
		{/if}
	{:else if ready}<p class="prep-empty">No tienes una estación activa asignada.</p>
	{:else}<p class="prep-empty">Abre el tablero con una sesión y permisos vigentes.</p>{/if}
</section>

<style>
	.prep-workspace{max-width:980px;margin:1.25rem auto;padding:clamp(.85rem,3vw,1.5rem);border:1px solid #cbd5e1;border-radius:1rem;background:#fff;color:#172033}
	.prep-workspace.prep-focus{position:fixed;inset:0;z-index:2147483000;box-sizing:border-box;width:100%;max-width:none;min-height:100vh;min-height:100dvh;margin:0;padding:clamp(1rem,3vw,2rem);overflow:auto;border:0;border-radius:0;background:#f1f5f9}.prep-workspace.prep-focus .prep-list{grid-template-columns:repeat(auto-fit,minmax(min(100%,22rem),1fr));gap:1.15rem}.prep-workspace.prep-focus .prep-card{padding:clamp(1rem,2vw,1.6rem);gap:.65rem}.prep-workspace.prep-focus .prep-card h3{font-size:clamp(1.35rem,2.4vw,2rem)}.prep-workspace.prep-focus .prep-detail{font-size:clamp(1.05rem,1.5vw,1.25rem)}.prep-workspace.prep-focus .prep-button{min-height:56px;font-size:1.05rem}
	.prep-workspace.prep-focus .prep-header{gap:.55rem}.prep-workspace.prep-focus .prep-header h2{font-size:1.3rem}.prep-workspace.prep-focus .prep-header p{margin:.15rem 0 0}.prep-workspace.prep-focus .prep-header-actions{gap:.35rem}.prep-workspace.prep-focus .prep-header-actions .prep-button{min-height:42px;padding:.5rem .7rem;font-size:.95rem}.prep-workspace.prep-focus .prep-connectivity{margin:.25rem 0}.prep-workspace.prep-focus .prep-selector{display:flex;align-items:center;gap:.6rem;max-width:none;margin:.45rem 0}.prep-workspace.prep-focus .prep-selector select{flex:1;min-height:42px}.prep-workspace.prep-focus .prep-lane{min-height:40px;padding:.4rem .55rem}.prep-workspace.prep-focus .prep-list{margin:.5rem 0;gap:.65rem}.prep-workspace.prep-focus .prep-card{padding:.85rem;gap:.35rem}.prep-workspace.prep-focus .prep-card .prep-button{min-height:48px;padding:.55rem .8rem}
	.prep-header{display:flex;align-items:center;justify-content:space-between;gap:1rem;flex-wrap:wrap}.prep-header h2{margin:0;font-size:1.45rem}.prep-header p{margin:.35rem 0 0;color:#475569}.prep-header-actions{display:flex;gap:.5rem;flex-wrap:wrap}.prep-connectivity{margin:.6rem 0;color:#334155;font-weight:650}
	.prep-selector{display:grid;gap:.45rem;max-width:26rem;margin:1rem 0}.prep-selector label{font-weight:700}.prep-selector select{min-height:48px;border:1px solid #64748b;border-radius:.6rem;padding:.65rem .75rem;background:#fff;color:inherit;font:inherit}
	.prep-lanes{display:flex;gap:.45rem;overflow-x:auto;padding:.2rem 0}.prep-lane{min-height:48px;flex:1 0 auto;padding:.55rem .7rem;border:1px solid #94a3b8;border-radius:.6rem;background:#fff;color:#164e63;font:inherit;font-weight:700}.prep-lane[aria-pressed="true"]{background:#164e63;color:#fff;border-color:#164e63}.prep-lane span{margin-left:.2rem}.prep-page-summary{margin:.7rem 0;color:#334155}.prep-pagination{display:flex;justify-content:space-between;gap:.7rem;margin-top:.8rem}
	.prep-list{list-style:none;padding:0;margin:1rem 0;display:grid;grid-template-columns:repeat(auto-fit,minmax(min(100%,18rem),1fr));gap:.9rem}.prep-card{display:flex;flex-direction:column;align-items:flex-start;gap:.4rem;padding:1rem;border:1px solid #cbd5e1;border-radius:.85rem;background:#f8fafc}.prep-card-heading{display:flex;align-items:flex-start;justify-content:space-between;gap:.8rem;width:100%}.prep-card h3{margin:0;font-size:1.15rem}.prep-card p{margin:.2rem 0}.prep-detail{line-height:1.5}.prep-time{font-size:.9rem;color:#475569}.prep-card-heading span{padding:.25rem .55rem;border-radius:999px;font-size:.85rem;font-weight:700;white-space:nowrap}.pending{background:#fef3c7;color:#713f12}.progress{background:#dbeafe;color:#1e3a8a}.prepared{background:#dcfce7;color:#14532d}
	.prep-button{min-height:48px;padding:.7rem 1rem;border-radius:.65rem;border:2px solid transparent;font:inherit;font-weight:700;cursor:pointer}.prep-button:focus-visible,.prep-selector select:focus-visible,.prep-lane:focus-visible{outline:3px solid #0f766e;outline-offset:2px}.prep-button:disabled,.prep-lane:disabled{opacity:.55;cursor:not-allowed}.primary{background:#0f766e;color:white}.secondary{background:white;color:#164e63;border-color:#94a3b8}.prep-alert,.prep-pending{padding:.8rem 1rem;border-radius:.65rem;background:#fff7ed;border:1px solid #fdba74;color:#7c2d12}.prep-notice{padding:.8rem 1rem;border-radius:.65rem;background:#ecfdf5;border:1px solid #86efac;color:#14532d}.prep-empty{padding:1rem;border-radius:.6rem;background:#f1f5f9;color:#334155}.prep-terminal{font-weight:700;color:#166534;margin-top:.5rem!important}.prep-actions{display:flex;gap:.5rem;flex-wrap:wrap}
	@media(max-width:560px){.prep-header{align-items:stretch}.prep-header-actions{display:grid;grid-template-columns:1fr 1fr}.prep-header-actions .prep-button{width:100%;padding:.65rem .45rem}.prep-card{padding:.85rem}.prep-card-heading{flex-wrap:wrap}.prep-pagination .prep-button{flex:1 1 0;padding-inline:.5rem}.prep-workspace.prep-focus{padding:.7rem}.prep-workspace.prep-focus .prep-header-actions{grid-template-columns:1fr 1fr}.prep-workspace.prep-focus .prep-lane{font-size:.92rem;padding:.35rem .4rem}}
	@media(prefers-reduced-motion:reduce){*{scroll-behavior:auto!important}}
</style>
