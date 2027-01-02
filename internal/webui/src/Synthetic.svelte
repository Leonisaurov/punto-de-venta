<script lang="ts">
	import { onMount, tick } from "svelte";
	import OrdersWorkspace from "./OrdersWorkspace.svelte";
	import PreparationWorkspace from "./PreparationWorkspace.svelte";
	import { isOrderQuoteData, type OrderProduct } from "./order-quote";
	import { loadPendingCatalog, savePendingCatalog, clearPendingCatalog, type PendingOrder, type OrdersClientContext } from "./pending-orders";

	type Category = { id: string; name: string; active: boolean; version: string };
	type Product = OrderProduct & { category_id:string };
	type Catalog = { categories: Category[]; products: Product[]; permissions: string[] };
	type SessionResponse = { authenticated: true; csrf_token: string; permissions: string[]; client_context?: OrdersClientContext };
	type SessionLimits = { absolute_seconds: number; inactivity_seconds: number };
	type CSRFResponse = { csrf_token: string; session_limits: SessionLimits };
	type OwnSession = { id: string; current: boolean; created_at: string; last_activity: string };
	type View = "loading" | "login" | "catalog" | "locked";

	let view = $state<View>("loading");
	let catalog = $state<Catalog | null>(null);
	let sessionPermissions = $state<string[]>([]);
	let credentialID = $state("");
	let password = $state("");
	let sessionMaximum = $state<SessionLimits | null>(null);
	let absoluteSeconds = $state(0);
	let inactivitySeconds = $state(0);
	let absoluteChoices = $derived(limitChoices(sessionMaximum?.absolute_seconds ?? 0, [900, 1800, 3600, 7200, 14400]));
	let idleChoices = $derived(limitChoices(Math.min(sessionMaximum?.inactivity_seconds ?? 0, absoluteSeconds), [60, 300, 600, 900, 1200]));
	let csrfToken = $state("");
	let ordersContext = $state<OrdersClientContext | null>(null);
	let ordersOpen = $state(false);
	let preparationOpen = $state(false);
	let search = $state("");
	let selectedCategoryID = $state("");
	let loginError = $state("");
	let credentialsInvalid = $state(false);
	let catalogError = $state("");
	let pageError = $state("");
	let logoutToken = "";
	let sessionExpired = $state(false);
	let busy = $state(false);
	let catalogLoading = $state(false);
	let showArchived = $state(false);
	let mutationError = $state("");
	let draftCategoryName = $state("");
	let draftProductName = $state("");
	let editingProductVersion = $state("");
	let editingCategoryVersion = $state("");
	let draftCategory = $state("");
	let priceTarget = $state<Product | null>(null);
	let newPrice = $state("");

	async function savePrice(): Promise<void> {
		const target = priceTarget;
		if (!target) return;
		const minor = decimalMinor(newPrice);
		if (minor === null) {
			mutationError = "Escribe un precio MXN válido con hasta dos decimales.";
			return;
		}
		if (await mutate("product.price.modify", {
			id: target.id, expected_version: target.version, price_minor: minor,
			currency_code: target.currency, currency_scale: 2,
		})) priceTarget = null;
	}

	let draftPrice = $state("0.00");
	let editingProductID = $state("");
	let editingProductName = $state("");
	let editingProductCategoryID = $state("");
	let editingCategoryID = $state("");
	let editingCategoryName = $state("");
	let catalogPending = $state<PendingOrder | undefined>();
 let catalogStorageReady = $state(false);
 let catalogRecoveryNotice = $state("");
 let catalogWriteBlocked = $derived(!catalogStorageReady || !!catalogPending);
 function catalogOwns(entry: PendingOrder): boolean {
  return !!ordersContext && entry.actor_id === ordersContext.actor_id && entry.installation_id === ordersContext.installation_id;
 }
 function catalogPermits(operation: unknown): boolean {
  switch(operation) {
   case "category.create": case "product.create": return can("catalog.create");
   case "category.update": case "product.update": return can("catalog.edit");
   case "category.archive": case "product.archive": return can("catalog.archive");
   case "product.price.modify": return can("catalog.price.modify");
   default: return false;
  }
 }
	function decimalMinor(value: string): string | null {
		const match = /^(0|[1-9]\d*)(?:\.(\d{1,2}))?$/.exec(value.trim());
		if (!match) return null;
		const amount = BigInt(match[1]) * 100n + BigInt((match[2] ?? "").padEnd(2,"0") || "0");
		return amount <= 9223372036854775807n ? amount.toString() : null;
	}

	let visibleProducts = $derived.by(() => {
		const query = search.trim().toLocaleLowerCase("es-MX");
		return (catalog?.products ?? []).filter((product) => {
			const matchesCategory = selectedCategoryID === "" || product.category_id === selectedCategoryID;
			const matchesName = query === "" || product.name.toLocaleLowerCase("es-MX").includes(query);
			return product.active === !showArchived && matchesCategory && matchesName;
		});
	});

	function isRecord(value: unknown): value is Record<string, unknown> {
		return typeof value === "object" && value !== null;
	}

	function isSessionResponse(value: unknown): value is SessionResponse {
		return isRecord(value) && value.authenticated === true && typeof value.csrf_token === "string" && value.csrf_token.length > 0;
	}

	function isCSRFResponse(value: unknown): value is CSRFResponse {
		if (!isRecord(value) || typeof value.csrf_token !== "string" || !value.csrf_token || !isRecord(value.session_limits)) return false;
		const limits = value.session_limits;
		return typeof limits.absolute_seconds === "number" && Number.isSafeInteger(limits.absolute_seconds) && limits.absolute_seconds > 0 &&
			typeof limits.inactivity_seconds === "number" && Number.isSafeInteger(limits.inactivity_seconds) &&
			limits.inactivity_seconds > 0 && limits.inactivity_seconds <= limits.absolute_seconds;
	}

	function limitChoices(maximum: number, candidates: number[]): number[] {
		if (maximum <= 0) return [];
		return [...new Set([maximum, ...candidates.filter(value => value < maximum)])].sort((a, b) => b - a);
	}

	function durationLabel(seconds: number): string {
		if (seconds % 3600 === 0) return `${seconds / 3600} h`;
		if (seconds % 60 === 0) return `${seconds / 60} min`;
		return `${seconds} s`;
	}

	function selectAbsolute(event: Event): void {
		absoluteSeconds = Number((event.currentTarget as HTMLSelectElement).value);
		if (sessionMaximum) inactivitySeconds = Math.min(inactivitySeconds, absoluteSeconds, sessionMaximum.inactivity_seconds);
	}

	function isCatalogResponse(value: unknown): value is Catalog {
		if (!isRecord(value) || !Array.isArray(value.categories) || !Array.isArray(value.products)) {
			return false;
		}
		return (
			value.categories.every(
				(category) => isRecord(category) && typeof category.id === "string" && typeof category.name === "string",
			) &&
			value.products.every(
				(product) =>
					isRecord(product) &&
					typeof product.id === "string" &&
					typeof product.name === "string" &&
					typeof product.category_id === "string" &&
					typeof product.price === "string" &&
					/^[A-Z]{3}$/.test(String(product.currency)) &&
					typeof product.active === "boolean" && isOrderQuoteData(product),
			) && Array.isArray(value.permissions) && value.permissions.every((permission) => typeof permission === "string")
		);
	}

	async function fetchBootstrapCSRF(): Promise<CSRFResponse> {
		const response = await fetch("/api/csrf", { signal: AbortSignal.timeout(5000), cache: "no-store", credentials: "same-origin" });
		if (!response.ok) {
			throw new Error("No se pudo preparar el formulario de acceso.");
		}
		const payload: unknown = await response.json();
		if (!isCSRFResponse(payload)) {
			throw new Error("La respuesta de seguridad no es válida.");
		}
		return payload;
	}

	// Every asynchronous writer belongs to one session epoch. A reset wins
	// even if a previous request already received headers or committed a write.
	let epoch = 0;
	let readSequence = 0;
	let probing = false;
	let suspended = $state(false);
	// Never silently adopt a different cookie in an already-open catalog.
	let observedSession = "";
	let retryLogout = $state(false);
	let archiveTarget = $state("");
	let sessionsOpen = $state(false);
	let ownSessions = $state<OwnSession[]>([]);
	let sessionsLoading = $state(false);
	let sessionRevoking = $state(false);
	let sessionsNotice = $state("");
	let sessionSequence = 0;
	let sessionTarget = $state<OwnSession | null>(null);
	let sessionDialog = $state<HTMLDialogElement>();
	const sessionDate = new Intl.DateTimeFormat("es-MX", { dateStyle: "medium", timeStyle: "medium" });

	function resetOwnSessions(): void {
		sessionSequence++;
		sessionsOpen = sessionsLoading = sessionRevoking = false;
		ownSessions = [];
		sessionsNotice = "";
		sessionTarget = null;
		if (sessionDialog?.open) {
			sessionDialog.returnValue = "";
			sessionDialog.close();
		}
	}

	function isOwnSessionResponse(value: unknown): value is { sessions: OwnSession[] } {
		if (!isRecord(value) || !Array.isArray(value.sessions) || value.sessions.length > 1024) return false;
		const rows = value.sessions;
		return rows.every(row => isRecord(row) && typeof row.id === "string" && /^[A-Za-z0-9_-]{22}$/.test(row.id) &&
			typeof row.current === "boolean" && typeof row.created_at === "string" && Number.isFinite(Date.parse(row.created_at)) &&
			typeof row.last_activity === "string" && Number.isFinite(Date.parse(row.last_activity))) &&
			rows.filter(row => row.current).length === 1 && new Set(rows.map(row => row.id)).size === rows.length;
	}

	async function loadOwnSessions(): Promise<void> {
		if (!sessionsOpen || !csrfToken || view !== "catalog") return;
		const version = epoch, sequence = ++sessionSequence;
		const current = () => version === epoch && sequence === sessionSequence && sessionsOpen;
		sessionsLoading = true;
		try {
			const response = await fetch("/api/sessions", {
				cache: "no-store", credentials: "same-origin", signal: AbortSignal.timeout(5000),
				headers: { "X-CSRF-Token": csrfToken },
			});
			if (!current()) return;
			if (response.status === 401 || response.status === 403) return requireLogin(true);
			if (!response.ok) throw new Error();
			const payload: unknown = await response.json();
			if (!current()) return;
			if (!isOwnSessionResponse(payload)) throw new Error();
			ownSessions = payload.sessions;
		} catch {
			if (current()) disconnected();
		} finally {
			if (current()) sessionsLoading = false;
		}
	}

	function toggleOwnSessions(): void {
		if (sessionsOpen) resetOwnSessions();
		else {
			sessionsOpen = true;
			void loadOwnSessions();
		}
	}

	async function confirmSessionRevoke(session: OwnSession): Promise<void> {
		if (session.current || sessionsLoading || sessionRevoking || sessionTarget || !sessionsOpen) return;
		const version = epoch;
		sessionTarget = session;
		await tick();
		if (version !== epoch || !sessionsOpen || sessionTarget?.id !== session.id || !sessionDialog) return;
		sessionDialog.returnValue = "";
		sessionDialog.showModal();
	}

	function finishSessionConfirmation(event: Event): void {
		const dialog = event.currentTarget as HTMLDialogElement;
		const choice = dialog.returnValue;
		dialog.returnValue = "";
		const target = sessionTarget;
		sessionTarget = null;
		if (choice === "revoke" && target && sessionsOpen) void revokeOwnSession(target);
	}

	async function revokeOwnSession(target: OwnSession): Promise<void> {
		if (!sessionsOpen || sessionRevoking || !csrfToken || target.current ||
			!ownSessions.some(row => row.id === target.id && !row.current)) return;
		const version = epoch;
		sessionRevoking = true;
		sessionsNotice = "";
		try {
			const response = await fetch("/api/sessions/revoke", {
				method: "POST", cache: "no-store", credentials: "same-origin", signal: AbortSignal.timeout(5000),
				headers: { "Content-Type": "application/json", "X-CSRF-Token": csrfToken },
				body: JSON.stringify({ id: target.id }),
			});
			if (version !== epoch || !sessionsOpen) return;
			if (response.status === 401 || response.status === 403) return requireLogin(true);
			if (response.status !== 204) throw new Error();
			await loadOwnSessions();
			if (version === epoch && sessionsOpen) {
				sessionsNotice = "La solicitud se completó. Revisa las sesiones activas.";
				sessionRevoking = false;
				await tick();
				if (version === epoch && sessionsOpen) document.getElementById("refresh-own-sessions")?.focus();
			}
		} catch {
			if (version === epoch) disconnected();
		} finally {
			if (version === epoch) sessionRevoking = false;
		}
	}


	function clearProtected(): number {
		epoch++;
		readSequence++;
		probing = busy = catalogLoading = false;
		catalog = null;
		sessionPermissions = [];
		ordersContext = null;
		ordersOpen = false;
		preparationOpen = false;
		resetOwnSessions();
		archiveTarget = "";
		csrfToken = credentialID = password = search = selectedCategoryID = "";
		sessionMaximum = null;
		absoluteSeconds = inactivitySeconds = 0;
		draftCategoryName = draftProductName = draftCategory = newPrice = "";
  catalogPending = undefined; catalogStorageReady = false; catalogRecoveryNotice = "";
		editingProductVersion = editingCategoryVersion = "";
		draftPrice = "0.00";
		priceTarget = null;
		cancelProductEdit();
		cancelCategoryEdit();
		showArchived = sessionExpired = credentialsInvalid = false;
		catalogError = pageError = loginError = "";
		view = "loading";
		return epoch;
	}

	function disconnected(): void {
		clearProtected();
		view = "locked";
	}

	async function requireLogin(expired: boolean): Promise<void> {
		const version = clearProtected();
		observedSession = "";
		retryLogout = false;
		logoutToken = "";
		sessionExpired = expired;
		view = "login";
		try {
			const bootstrap = await fetchBootstrapCSRF();
			if (version === epoch) {
				csrfToken = bootstrap.csrf_token;
				sessionMaximum = bootstrap.session_limits;
				absoluteSeconds = sessionMaximum.absolute_seconds;
				inactivitySeconds = sessionMaximum.inactivity_seconds;
			}
		} catch {
			if (version === epoch) pageError = "No se pudo preparar el acceso. Comprueba la conexión.";
		}
	}

	function denyCatalog(): void {
		const token = csrfToken;
		clearProtected();
		csrfToken = token;
		catalogError = "Tu cuenta no tiene permiso para consultar el catálogo.";
		view = "catalog";
	}

	async function loadCatalog(passive = false): Promise<void> {
		const version = epoch;
		const sequence = ++readSequence;
		const current = () => version === epoch && sequence === readSequence;
		catalogLoading = true;
		catalogError = "";
		try {
			const query = new URLSearchParams();
			if (showArchived) query.set("archived", "1");
			if (passive) query.set("passive", "1");
			const response = await fetch("/api/catalog?" + query, {
				cache: "no-store", credentials: "same-origin", signal: AbortSignal.timeout(8000),
				headers: { "X-CSRF-Token": csrfToken },
			});
			if (!current()) return;
			if (response.status === 401) return requireLogin(true);
			if (response.status === 403) return denyCatalog();
			if (!response.ok) throw new Error();
			const payload: unknown = await response.json();
			if (!current()) return;
			if (!isCatalogResponse(payload) || !payload.permissions.includes("catalog.read")) throw new Error();
			if (catalog && JSON.stringify(payload.permissions) !== JSON.stringify(catalog.permissions)) {
				const token = csrfToken;
				const context = ordersContext;
				// The successful catalog response was bound to this CSRF
				// synchronizer; retain only the unchanged authenticated identity.
				// The protected UI/drafts are still cleared on permission changes.
				clearProtected();
				csrfToken = token;
				ordersContext = context;
				// This response came from the current authenticated session and
				// carries the current permission projection. Restore it after the
				// protected UI reset while the catalog is fetched again.
				sessionPermissions = payload.permissions;
				return loadCatalog(true);
			}
			archiveTarget = "";
			catalog = payload;
   try {
    const outstanding = await loadPendingCatalog();
    if (!current()) return;
    catalogPending = outstanding;
    catalogStorageReady = !!ordersContext;
   } catch {
    if (!current()) return;
    catalogStorageReady = false;
   }
   priceTarget = null;
			if (!catalog.categories.some((category) => category.id === selectedCategoryID)) selectedCategoryID = "";
			view = "catalog";
		} catch {
			if (current()) disconnected();
		} finally {
			if (current()) catalogLoading = false;
		}
	}

 async function dispatchCatalog(entry: PendingOrder, version: number, token: string): Promise<boolean> {
  const current = () => version === epoch && token === csrfToken && catalogOwns(entry);
  if (!current() || !catalogPermits(entry.body.operation)) return false;
  const response = await fetch("/api/catalog/mutations", {
   method: "POST", credentials: "same-origin", cache: "no-store", signal: AbortSignal.timeout(8000),
   headers: { "Content-Type": "application/json", "X-CSRF-Token": token },
   body: JSON.stringify(entry.body),
  });
  if (response.ok || response.headers.get("X-PVD-Catalog-Rejected") === "1") {
   await clearPendingCatalog(entry);
   if (!current()) return false;
   const outstanding = await loadPendingCatalog();
   if (!current()) return false;
   catalogPending = outstanding;
  }
  if (!current()) return false;
  if (response.status === 401) { await requireLogin(true); return false; }
  if (response.status === 403) { await bootstrap(); return false; }
  if (!response.ok) {
   const message = await response.text();
   if (current()) mutationError = catalogPending ? "Resultado incierto. Comprueba el cambio pendiente antes de repetirlo." : message.trim() || "No se pudo guardar el cambio.";
   return false;
  }
  if (entry.body.operation === "category.create") draftCategoryName = "";
  if (entry.body.operation === "product.create") { draftProductName = ""; draftPrice = "0.00"; draftCategory = ""; }
  await loadCatalog();
  return version === epoch;
 }

 async function mutate(operation: string, fields: Record<string, string | number>): Promise<boolean> {
  if (busy || !csrfToken || !catalog || view !== "catalog" || !ordersContext || catalogWriteBlocked || !catalogPermits(operation)) return false;
  const version = epoch, token = csrfToken;
  const entry: PendingOrder = {actor_id:ordersContext.actor_id,installation_id:ordersContext.installation_id,body:{operation,idempotency_key:crypto.randomUUID(),...fields}};
  busy = true; mutationError = ""; catalogRecoveryNotice = "";
  try {
   if (!await savePendingCatalog(entry)) {
    const existing = await loadPendingCatalog();
    if (version === epoch) { catalogPending = existing; mutationError = "Otra pestaña guardó un cambio. Compruébalo antes de continuar."; }
    return false;
   }
   if (version !== epoch || token !== csrfToken || !catalogOwns(entry)) return false;
   catalogPending = entry;
   return await dispatchCatalog(entry,version,token);
  } catch {
   if (version === epoch) disconnected();
   return false;
  } finally {
   if (version === epoch) busy = false;
  }
 }

 async function recoverCatalog(retry = false): Promise<void> {
  if (busy || !csrfToken || !ordersContext || view !== "catalog") return;
  const version = epoch, token = csrfToken;
  const current = () => version === epoch && token === csrfToken;
  busy = true; mutationError = ""; catalogRecoveryNotice = "";
  try {
   const entry = await loadPendingCatalog();
   if (!current()) return;
   catalogPending = entry;
   if (!entry || !catalogOwns(entry) || !catalogPermits(entry.body.operation)) return;
   const response = await fetch("/api/catalog/reconcile", {method:"POST", credentials:"same-origin",cache:"no-store",signal:AbortSignal.timeout(8000),
    headers:{"Content-Type":"application/json","X-CSRF-Token":token},body:JSON.stringify(entry.body)});
   if (!current()) return;
   if (response.status === 401) { await requireLogin(true); return; }
   if (response.status === 403) { await bootstrap(); return; }
   if (!response.ok) throw new Error();
   const result: unknown = await response.json();
   if (!current() || !catalogOwns(entry) || !catalogPermits(entry.body.operation)) return;
   if (!isRecord(result) || typeof result.confirmed !== "boolean") throw new Error();
   if (result.confirmed) {
    await clearPendingCatalog(entry);
    if (!current()) return;
    await loadCatalog();
    if (current()) catalogRecoveryNotice = "Cambio pendiente confirmado. El catálogo muestra el estado actual.";
   } else if (retry) {
    // Recheck the durable slot; never substitute a new key for this intent.
    const outstanding = await loadPendingCatalog();
    if (!current() || outstanding?.body.idempotency_key !== entry.body.idempotency_key) return;
    if (await dispatchCatalog(entry,version,token) && current()) catalogRecoveryNotice = "Cambio pendiente confirmado.";
   } else catalogRecoveryNotice = "El cambio sigue sin confirmación. Puedes reintentar la misma operación.";
  } catch {
   if (current()) mutationError = "No se pudo comprobar el cambio pendiente. Se conserva para recuperarlo.";
  } finally {
   if (current()) busy = false;
  }
 }

	function startProductEdit(product: Product): void {
		priceTarget = null;
		editingProductID = product.id;
		editingProductName = product.name;
		editingProductVersion = product.version;
		editingProductCategoryID = product.category_id;
		editingCategoryID = "";
		mutationError = "";
	}

	function cancelProductEdit(): void {
		editingProductID = "";
		editingProductVersion = "";
		editingProductName = "";
		editingProductCategoryID = "";
		mutationError = "";
	}

	async function saveProductEdit(product: Product): Promise<void> {
		const saved = await mutate("product.update", {
			id: product.id,
			expected_version: editingProductVersion,
			name: editingProductName,
			category_id: editingProductCategoryID,
		});
		if (saved) cancelProductEdit();
	}

	function startCategoryEdit(category: Category): void {
		priceTarget = null;
		editingCategoryID = category.id;
		editingCategoryName = category.name;
		editingCategoryVersion = category.version;
		editingProductID = "";
		mutationError = "";
	}

	function cancelCategoryEdit(): void {
		editingCategoryID = "";
		editingCategoryVersion = "";
		editingCategoryName = "";
		mutationError = "";
	}

	async function saveCategoryEdit(category: Category): Promise<void> {
		const saved = await mutate("category.update", {
			id: category.id,
			expected_version: editingCategoryVersion,
			name: editingCategoryName,
		});
		if (saved) cancelCategoryEdit();
	}

	function can(permission: string): boolean {
		return sessionPermissions.includes(permission);
	}

	function setArchived(value: boolean): void { archiveTarget = ""; showArchived = value; selectedCategoryID = ""; void loadCatalog(); }

	async function checkSession(version: number, initial: boolean): Promise<void> {
		try {
			const response = await fetch("/api/session", {
				cache: "no-store", credentials: "same-origin", signal: AbortSignal.timeout(5000),
			});
			if (version !== epoch) return;
			if (response.status === 401) return requireLogin(!initial || observedSession !== "");
			if (!response.ok) throw new Error();
			const payload: unknown = await response.json();
			if (version !== epoch) return;
			if (!isSessionResponse(payload) || !Array.isArray(payload.permissions)
				|| !payload.permissions.every((p) => typeof p === "string")) throw new Error();
			if (retryLogout) {
				if (logoutToken !== payload.csrf_token) return requireLogin(true);
				csrfToken = payload.csrf_token;
				return logout();
			}
			if (observedSession && payload.csrf_token !== observedSession) return requireLogin(true);
			observedSession = payload.csrf_token;
			csrfToken = payload.csrf_token;
			ordersContext = payload.client_context ?? null;
			if (!payload.permissions.includes("catalog.read")) {
				if (!payload.permissions.includes("orders.preparation.read")) {
					denyCatalog();
					return;
				}
				const wasPreparation = preparationOpen;
				if (initial || JSON.stringify(payload.permissions) !== JSON.stringify(sessionPermissions)) clearProtected();
				csrfToken = payload.csrf_token;
				ordersContext = payload.client_context ?? null;
				sessionPermissions = payload.permissions;
				catalog = null;
				catalogError = "";
				if (!wasPreparation) view = "catalog";
				return;
			}
			sessionPermissions = payload.permissions;
			if (initial || JSON.stringify(payload.permissions) !== JSON.stringify(catalog?.permissions)) {
				clearProtected();
				csrfToken = payload.csrf_token;
				ordersContext = payload.client_context ?? null;
				sessionPermissions = payload.permissions;
				await loadCatalog(true);
			}
		} catch {
			if (version === epoch) disconnected();
		}
	}

	function bootstrap(): Promise<void> {
		return checkSession(clearProtected(), true);
	}

	async function probe(): Promise<void> {
		if (probing || document.hidden) return;
		const version = epoch;
		probing = true;
		try { await checkSession(version, false); }
		finally { if (version === epoch) probing = false; }
	}

	onMount(() => {
		const hide = () => {
			suspended = true;
			clearProtected();
		};
		const resume = () => {
			if (document.hidden) return;
			if (suspended) {
				suspended = false;
				void bootstrap();
			} else if (view === "catalog") {
				void checkSession(epoch, false);
			}
		};
		const visibility = () => document.hidden ? hide() : resume();
		const restored = (event: PageTransitionEvent) => { if (event.persisted) resume(); };
		const offline = () => disconnected();
		document.addEventListener("visibilitychange", visibility);
		window.addEventListener("pagehide", hide);
		window.addEventListener("pageshow", restored);
		window.addEventListener("focus", resume);
		window.addEventListener("offline", offline);
		const interval = window.setInterval(probe, 3000);
		if (document.hidden) hide(); else void bootstrap();
		return () => {
			epoch++;
			window.clearInterval(interval);
			document.removeEventListener("visibilitychange", visibility);
			window.removeEventListener("pagehide", hide);
			window.removeEventListener("pageshow", restored);
			window.removeEventListener("focus", resume);
			window.removeEventListener("offline", offline);
		};
	});

	async function submitLogin(event: SubmitEvent): Promise<void> {
		event.preventDefault();
		if (busy || csrfToken === "" || !sessionMaximum) return;
		const version = epoch;
		if (!absoluteChoices.includes(absoluteSeconds) || !idleChoices.includes(inactivitySeconds)) {
			loginError = "Selecciona límites de sesión válidos.";
			return;
		}
		const selector = credentialID.trim();
		if (!/^[0-9a-f]{32}$/.test(selector)) {
			loginError = "El identificador de acceso debe tener 32 caracteres hexadecimales.";
			credentialsInvalid = true;
			return;
		}
		busy = true;
		loginError = "";
		credentialsInvalid = false;
		pageError = "";
		try {
			const response = await fetch("/api/login", {
				signal: AbortSignal.timeout(12000),
				method: "POST",
				credentials: "same-origin",
				cache: "no-store",
				headers: { "Content-Type": "application/json", "X-CSRF-Token": csrfToken },
				body: JSON.stringify({
					credential_id: selector, password,
					...(absoluteSeconds !== sessionMaximum.absolute_seconds || inactivitySeconds !== sessionMaximum.inactivity_seconds ?
						{ session_limits: { absolute_seconds: absoluteSeconds, inactivity_seconds: inactivitySeconds } } : {}),
				}),
			});
			if (version !== epoch) return;
			password = "";
			if (response.status === 401) {
				loginError = "No se pudo iniciar sesión. Revisa el identificador y la contraseña.";
				credentialsInvalid = true;
				return;
			}
			if (response.status === 400) {
					loginError = "Los límites de sesión no son válidos. Revisa la duración seleccionada.";
					return;
				}
				if (response.status === 503) {
				loginError = "El acceso está temporalmente ocupado. Espera un momento e inténtalo de nuevo.";
				return;
			}
			if (!response.ok) {
				throw new Error("No se pudo completar el inicio de sesión.");
			}
			const payload: unknown = await response.json();
			if (version !== epoch) return;
			if (!isSessionResponse(payload)) {
				throw new Error("La respuesta de sesión no es válida.");
			}
			observedSession = csrfToken = payload.csrf_token;
			sessionExpired = false;
			view = "loading";
			await checkSession(version, true);
		} catch {
			if (version !== epoch) return;
			password = "";
			loginError = "No se pudo conectar con la aplicación local. Inténtalo de nuevo.";
		} finally {
			if (version === epoch) busy = false;
		}
	}

	async function logout(): Promise<void> {
		if (busy || !csrfToken) return;
		const token = csrfToken;
		const version = clearProtected();
		retryLogout = true;
		logoutToken = token;
		try {
			const response = await fetch("/api/logout", {
				method: "POST", credentials: "same-origin", cache: "no-store",
				headers: { "X-CSRF-Token": token }, signal: AbortSignal.timeout(8000),
			});
			if (version !== epoch) return;
			if (response.status !== 204) throw new Error();
			retryLogout = false;
			await requireLogin(false);
		} catch {
			if (version === epoch) disconnected();
		}
	}
</script>

<div class="synthetic-app">
	<header class="app-header">
		<a class="brand" href="/" aria-label="Punto de Venta, inicio">
			<span class="brand-mark" aria-hidden="true">PV</span>
			<span>Punto de Venta</span>
		</a>
		<p class="environment">Entorno sintético · datos ficticios</p>
	</header>

	{#if view === "loading"}
		<main class="loading-screen" aria-busy="true">
			<p role="status">Comprobando la sesión y el catálogo…</p>
		</main>
	{:else if view === "locked"}
		<main class="loading-screen">
			<p role="alert">{retryLogout ? "No se pudo confirmar el cierre de sesión." : "No se pudo verificar el acceso. Comprueba la conexión y revisa los cambios guardados antes de repetirlos."}</p>
			<button class="primary-button" type="button" onclick={() => bootstrap()}>{retryLogout ? "Reintentar cierre" : "Reintentar conexión"}</button>
		</main>
	{:else if view === "login"}
		<main class="login-page">
			<section class="login-introduction" aria-labelledby="login-title">
				<h1 id="login-title">Consulta el catálogo local</h1>
				<p>Inicia sesión con el actor sintético creado durante la configuración atendida.</p>
				<p class="synthetic-notice">Este entorno usa datos ficticios temporales. No introduzcas datos reales.</p>
			</section>
			<section class="login-panel" aria-labelledby="login-form-title">
				<h2 id="login-form-title">Iniciar sesión</h2>
				{#if sessionExpired}
					<p class="notice" role="status">La sesión terminó. Vuelve a iniciar sesión para consultar el catálogo.</p>
				{/if}
				{#if pageError}
					<p class="error-message" role="alert">{pageError}</p>
					<button class="secondary-button retry-button" type="button" onclick={() => bootstrap()}>
						Reintentar conexión
					</button>
				{/if}
				<form action="/api/login" method="POST" aria-labelledby="login-form-title" onsubmit={submitLogin}>
					<label for="credential-id">Identificador de acceso</label>
					<input
						id="credential-id"
						name="username"
						type="text"
						autocomplete="username"
						inputmode="text"
						autocorrect="off"
						autocapitalize="none"
						enterkeyhint="next"
						maxlength="32"
						spellcheck="false"
						aria-invalid={credentialsInvalid ? "true" : undefined}
						aria-describedby={credentialsInvalid ? "login-error" : undefined}
						oninput={() => {
							loginError = "";
							credentialsInvalid = false;
						}}
						required
						bind:value={credentialID}
					/>
					<label for="actor-password">Contraseña</label>
					<input
						id="actor-password"
						name="password"
						type="password"
						autocomplete="current-password"
						enterkeyhint="go"
						aria-invalid={credentialsInvalid ? "true" : undefined}
						aria-describedby={credentialsInvalid ? "login-error" : undefined}
						oninput={() => {
							loginError = "";
							credentialsInvalid = false;
						}}
						required
						bind:value={password}
					/>
					{#if sessionMaximum}
						<details class="session-limit-details">
							<summary>Limitar la duración de esta sesión</summary>
							<fieldset aria-describedby="session-limit-help" disabled={busy}>
								<legend>Duración de la sesión</legend>
								<p id="session-limit-help">Puedes reducir los límites permitidos por el servidor para este acceso. No cambia otras sesiones ni se guarda como preferencia.</p>
								<label for="session-absolute">Duración máxima</label>
								<select id="session-absolute" name="absolute_seconds" value={absoluteSeconds} onchange={selectAbsolute}>
									{#each absoluteChoices as seconds}
										<option value={seconds}>{durationLabel(seconds)}{seconds === sessionMaximum.absolute_seconds ? " (máximo permitido)" : ""}</option>
									{/each}
								</select>
								<label for="session-idle">Cerrar tras inactividad</label>
								<select id="session-idle" name="inactivity_seconds" bind:value={inactivitySeconds}>
									{#each idleChoices as seconds}
										<option value={seconds}>{durationLabel(seconds)}{seconds === sessionMaximum.inactivity_seconds ? " (máximo permitido)" : ""}</option>
									{/each}
								</select>
							</fieldset>
						</details>
					{/if}
					{#if loginError}
						<p id="login-error" class="error-message" role="alert">{loginError}</p>
					{/if}
					<button class="primary-button" type="submit" disabled={busy || csrfToken === ""}>
						{busy ? "Verificando…" : "Iniciar sesión"}
					</button>
				</form>
			</section>
		</main>
	{:else}
		<main class={ordersOpen ? "catalog-page orders-mode" : "catalog-page"}>
			<div class="catalog-heading">
				<div>
					<h1>{can("catalog.read") ? "Catálogo" : "Estación de preparación"}</h1>
					<p>Entorno sintético{can("catalog.read") ? ` · catálogo ${showArchived ? "archivado" : "activo"}` : " · acceso limitado a estaciones autorizadas"}</p>
				</div>
				<div class="catalog-actions">
					{#if can("catalog.read") && can("orders.read")}
						<button class="secondary-button" type="button" onclick={() => ordersOpen = !ordersOpen} aria-pressed={ordersOpen}>{ordersOpen ? "Volver al catálogo" : "Cuentas y mesas"}</button>
					{/if}
					{#if sessionPermissions.includes("orders.preparation.read")}
						<button class="secondary-button" type="button" onclick={() => preparationOpen = !preparationOpen} aria-pressed={preparationOpen}>{preparationOpen ? "Ocultar preparación" : "Estación de preparación"}</button>
					{/if}
					{#if can("catalog.read")}
						<button class="secondary-button" type="button" onclick={() => loadCatalog()} disabled={catalogLoading || busy}>{catalogLoading ? "Actualizando…" : "Actualizar catálogo"}</button>
					{/if}
					<button class="secondary-button" type="button" onclick={toggleOwnSessions} aria-expanded={sessionsOpen} aria-controls="own-sessions-panel" disabled={busy || sessionRevoking}>
						{sessionsOpen ? "Ocultar mis sesiones" : "Mis sesiones"}
					</button>
					<button class="secondary-button logout-button" type="button" onclick={logout} disabled={busy}>
						Cerrar sesión
					</button>
				</div>
			</div>
			{#if preparationOpen}
				<PreparationWorkspace csrf={csrfToken} context={ordersContext} permissions={sessionPermissions} online={view === "catalog" && !suspended} onLogout={logout} />
			{/if}
			{#if sessionPermissions.includes("catalog.read")}
			{#if ordersOpen && can("orders.read")}
				<OrdersWorkspace csrf={csrfToken} context={ordersContext} permissions={sessionPermissions} products={catalog?.products ?? []} online={view === "catalog" && !suspended} />
			{/if}
			<section id="own-sessions-panel" class="session-panel" aria-labelledby="own-sessions-title" hidden={!sessionsOpen}>
				{#if sessionsOpen}
					<div class="session-panel-heading">
						<div>
							<h2 id="own-sessions-title">Mis sesiones activas</h2>
							<p>Consulta los accesos de tu propia cuenta. No se muestran datos de otros usuarios ni identificadores de dispositivos.</p>
						</div>
						<button id="refresh-own-sessions" class="secondary-button" type="button" onclick={() => { sessionsNotice = ""; void loadOwnSessions(); }} disabled={sessionsLoading || sessionRevoking}>Actualizar sesiones</button>
					</div>
					{#if sessionsLoading && ownSessions.length === 0}
						<p class="inline-status">Consultando sesiones…</p>
					{:else}
						<ul class="session-list" aria-busy={sessionsLoading || sessionRevoking}>
							{#each ownSessions as session, index (session.id)}
								<li class="session-card">
									<div>
										<h3>{session.current ? "Esta sesión" : "Otra sesión " + index}</h3>
										<dl>
											<div><dt>Inicio</dt><dd><time datetime={session.created_at}>{sessionDate.format(new Date(session.created_at))}</time></dd></div>
											<div><dt>Última actividad</dt><dd><time datetime={session.last_activity}>{sessionDate.format(new Date(session.last_activity))}</time></dd></div>
										</dl>
									</div>
									{#if session.current}<span class="session-badge">Actual</span>
									{:else}<button class="secondary-button" type="button" onclick={() => confirmSessionRevoke(session)} disabled={sessionsLoading || sessionRevoking}>Revocar sesión {index}</button>{/if}
								</li>
							{/each}
						</ul>
					{/if}
					<p class="session-status" role="status">{sessionsNotice}</p>
				{/if}
			</section>
			<dialog bind:this={sessionDialog} class="session-confirm" aria-labelledby="revoke-session-title" aria-describedby="revoke-session-description" onclose={finishSessionConfirmation}>
				<h2 id="revoke-session-title">¿Revocar esta sesión?</h2>
				<p id="revoke-session-description">Se cerrará el otro acceso. Tu sesión actual permanecerá activa.</p>
				{#if sessionTarget}<p>Inicio: <time datetime={sessionTarget.created_at}>{sessionDate.format(new Date(sessionTarget.created_at))}</time>.</p>{/if}
				<form method="dialog" class="catalog-actions">
					<button class="session-danger-button" value="revoke">Revocar sesión</button>
					<!-- svelte-ignore a11y_autofocus (safe initial focus inside a native destructive confirmation) -->
					<button class="secondary-button" value="cancel" autofocus>Cancelar</button>
				</form>
			</dialog>
			<div class="catalog-actions" aria-label="Estado del catálogo">
				<button class="secondary-button" aria-pressed={!showArchived} onclick={() => setArchived(false)} type="button">Activos</button>
				<button class="secondary-button" aria-pressed={showArchived} onclick={() => setArchived(true)} type="button">Archivados</button>
			</div>
			{#if mutationError}<p class="error-message" role="alert">{mutationError}</p>{/if}
   {#if catalogRecoveryNotice}<p class="notice" role="status">{catalogRecoveryNotice}</p>{/if}
   {#if catalogPending}
    <section class="login-panel" aria-label="Cambio pendiente de catálogo">
     <p class="notice" role="status">Hay un cambio de catálogo sin confirmación. Compruébalo antes de realizar otro.</p>
     {#if catalogOwns(catalogPending) && catalogPermits(catalogPending.body.operation)}
      <button class="secondary-button" type="button" onclick={() => recoverCatalog()} disabled={busy}>Comprobar cambio pendiente</button>
      <button class="secondary-button" type="button" onclick={() => recoverCatalog(true)} disabled={busy}>Reintentar el mismo cambio</button>
     {:else}
      <p>La sesión o los permisos actuales no permiten recuperar este cambio.</p>
     {/if}
    </section>
   {:else if !catalogStorageReady && (can("catalog.create") || can("catalog.edit") || can("catalog.archive") || can("catalog.price.modify"))}
    <p class="notice" role="status">El almacenamiento de recuperación no está disponible. No se enviarán cambios de catálogo.</p>
   {/if}

			{#if can("catalog.create")}
			<section class="login-panel" aria-labelledby="create-category-title">
				<h2 id="create-category-title">Crear categoría</h2>
				<form onsubmit={(event) => { event.preventDefault(); void mutate("category.create", {name:draftCategoryName}); }}>
					<label for="new-category">Nombre</label><input id="new-category" bind:value={draftCategoryName} required maxlength="120" />
					<button class="primary-button" disabled={busy || catalogWriteBlocked || showArchived}>Crear categoría</button>
				</form>
			</section>
			<section class="login-panel" aria-labelledby="create-product-title">
				<h2 id="create-product-title">Crear producto</h2>
				<form onsubmit={(event) => { event.preventDefault(); const minor = decimalMinor(draftPrice); if (minor === null) { mutationError = "Escribe un precio MXN válido con hasta dos decimales."; return; } void mutate("product.create", {name:draftProductName,category_id:draftCategory,price_minor:minor,currency_code:"MXN",currency_scale:2}); }}>
					<label for="new-product">Nombre</label><input id="new-product" bind:value={draftProductName} required maxlength="120" />
					<label for="new-product-category">Categoría</label><select id="new-product-category" bind:value={draftCategory} required><option value="">Selecciona</option>{#each catalog?.categories.filter((item)=>item.active) ?? [] as category}<option value={category.id}>{category.name}</option>{/each}</select>
					<label for="new-product-price">Precio inicial (MXN)</label><input id="new-product-price" inputmode="decimal" bind:value={draftPrice} required />
					<button class="primary-button" disabled={busy || catalogWriteBlocked || showArchived}>Crear producto</button>
				</form>
			</section>
			{/if}

			<div class="catalog-layout">
				<aside class="category-panel" aria-label="Filtros del catálogo">
					<h2>Categorías</h2>
					<div class="category-list" role="group" aria-label="Seleccionar categoría">
						<button
							class={{ selected: selectedCategoryID === "" }}
							aria-pressed={selectedCategoryID === ""}
							type="button"
							onclick={() => (selectedCategoryID = "")}
						>
							Todos los productos
						</button>
						{#each catalog?.categories ?? [] as category (category.id)}
							<div class="category-item">
								<button
									data-category-id={category.id}
									class={{ selected: selectedCategoryID === category.id }}
									aria-pressed={selectedCategoryID === category.id}
									type="button"
									onclick={() => (selectedCategoryID = category.id)}
								>
									{category.name}
								</button>
								{#if !showArchived && can("catalog.edit")}
									<div class="category-actions">
										{#if editingCategoryID === category.id}
											<form class="inline-edit-form" aria-label={`Renombrar categoría ${category.name}`} onsubmit={(event) => { event.preventDefault(); void saveCategoryEdit(category); }}>
												<label for={`edit-category-${category.id}`}>Nuevo nombre de categoría</label>
												<input id={`edit-category-${category.id}`} bind:value={editingCategoryName} required maxlength="120" />
												{#if category.version !== editingCategoryVersion}<p role="alert">La categoría cambió desde que abriste este formulario. Tu borrador no se guardará sobre la versión nueva.</p><button type="button" class="secondary-button" onclick={() => startCategoryEdit(category)}>Empezar con la versión actual</button>{/if}
												<div class="form-actions"><button class="primary-button" type="submit" disabled={busy || catalogWriteBlocked}>Guardar nombre</button><button class="secondary-button" type="button" onclick={cancelCategoryEdit} disabled={busy}>Cancelar</button></div>
											</form>
										{:else}
											<button type="button" class="secondary-button" onclick={() => startCategoryEdit(category)} disabled={busy || catalogWriteBlocked}>Renombrar</button>
										{/if}
										{#if can("catalog.archive")}
											{#if archiveTarget === category.id}
												<div class="form-actions">
													<span>¿Archivar «{category.name}»?</span>
													<button type="button" class="secondary-button" disabled={busy || catalogWriteBlocked} onclick={() => { archiveTarget = ""; void mutate("category.archive", {id: category.id, expected_version: category.version}); }}>Confirmar archivo</button>
													<button type="button" class="secondary-button" disabled={busy || catalogWriteBlocked} onclick={() => archiveTarget = ""}>Cancelar archivo</button>
												</div>
											{:else}
												<button type="button" class="secondary-button" disabled={busy || catalogWriteBlocked} onclick={() => archiveTarget = category.id}>Archivar</button>
											{/if}
										{/if}
									</div>
								{/if}
							</div>
						{/each}
					</div>
				</aside>
				<section class="products-section" aria-labelledby="products-title">
					<div class="products-toolbar">
						<h2 id="products-title">Productos</h2>
						<search class="search-field" aria-label="Buscar productos">
							<label for="product-search">Buscar por nombre</label>
							<input id="product-search" name="product-search" type="search" autocomplete="off" enterkeyhint="search" placeholder="Ej. Café de olla" bind:value={search} />
						</search>
					</div>
					{#if !catalogLoading && !catalogError && visibleProducts.length > 0}
						<p class="result-count" role="status">{visibleProducts.length} {visibleProducts.length === 1 ? "producto" : "productos"}</p>
					{/if}
					{#if catalogLoading}
						<p class="inline-status" role="status">Cargando productos…</p>
					{:else if catalogError}
						<div class="empty-state" role="alert">
							<p>{catalogError}</p>
							<button class="secondary-button" type="button" onclick={() => loadCatalog()}>Volver a intentar</button>
						</div>
					{:else if visibleProducts.length === 0}
						<p class="empty-state" role="status">
							{search.trim() ? "No hay productos que coincidan con la búsqueda." : "Esta categoría todavía no tiene productos activos."}
						</p>
					{:else}
						<ul class="product-list" role="list">
							{#each visibleProducts as product (product.id)}
								<li class="product-row" data-product-id={product.id}>
									<div class="product-description">
										<h3>{product.name}</h3>
										<p>{catalog?.categories.find((category) => category.id === product.category_id)?.name ?? "Sin categoría"}</p>
									</div>
									<p class="product-price"><span>{product.currency}</span> {product.price}</p>
									{#if !showArchived && product.active && product.currency === "MXN" && can("catalog.price.modify")}
										{#if priceTarget?.id === product.id}
											<form class="inline-edit-form product-edit-form" aria-label={`Cambiar precio de ${product.name}`} onsubmit={(event) => { event.preventDefault(); void savePrice(); }}>
												<label for={`price-${product.id}`}>Nuevo precio (MXN)</label>
												<input id={`price-${product.id}`} inputmode="decimal" maxlength="20" bind:value={newPrice} required />
												<div class="form-actions">
													<button class="primary-button" type="submit" disabled={busy || catalogWriteBlocked}>Guardar precio</button>
													<button class="secondary-button" type="button" onclick={() => { priceTarget = null; mutationError = ""; }} disabled={busy || catalogWriteBlocked}>Cancelar</button>
												</div>
											</form>
										{:else}
											<button class="secondary-button" type="button" disabled={busy || catalogWriteBlocked} onclick={() => {
												cancelProductEdit();
												cancelCategoryEdit();
												priceTarget = product;
												newPrice = product.price;
											}}>Cambiar precio</button>
										{/if}
									{/if}
									{#if !showArchived && can("catalog.edit")}
										{#if editingProductID === product.id}
											<form class="inline-edit-form product-edit-form" aria-label={`Editar ${product.name}`} onsubmit={(event) => { event.preventDefault(); void saveProductEdit(product); }}>
												<label for={`edit-product-name-${product.id}`}>Nombre del producto</label>
												<input id={`edit-product-name-${product.id}`} bind:value={editingProductName} required maxlength="120" />
												<label for={`edit-product-category-${product.id}`}>Categoría activa</label>
												<select id={`edit-product-category-${product.id}`} bind:value={editingProductCategoryID} required>
													{#each catalog?.categories.filter((item) => item.active) ?? [] as category (category.id)}<option value={category.id}>{category.name}</option>{/each}
													</select>
												{#if product.version !== editingProductVersion}<p role="alert">El producto cambió desde que abriste este formulario. Tu borrador no se guardará sobre la versión nueva.</p><button type="button" class="secondary-button" onclick={() => startProductEdit(product)}>Empezar con la versión actual</button>{/if}
												<div class="form-actions"><button class="primary-button" type="submit" disabled={busy || catalogWriteBlocked}>Guardar cambios</button><button class="secondary-button" type="button" onclick={cancelProductEdit} disabled={busy}>Cancelar</button></div>
											</form>
										{:else}
											<button class="secondary-button" type="button" onclick={() => startProductEdit(product)} disabled={busy || catalogWriteBlocked}>Editar nombre/categoría</button>
										{/if}
									{/if}
									{#if !showArchived && can("catalog.archive")}
										{#if archiveTarget === product.id}
											<div class="form-actions">
												<span>¿Archivar «{product.name}»?</span>
												<button type="button" class="secondary-button" disabled={busy || catalogWriteBlocked} onclick={() => { archiveTarget = ""; void mutate("product.archive", {id: product.id, expected_version: product.version}); }}>Confirmar archivo</button>
												<button type="button" class="secondary-button" disabled={busy || catalogWriteBlocked} onclick={() => archiveTarget = ""}>Cancelar archivo</button>
											</div>
										{:else}
											<button type="button" class="secondary-button" disabled={busy || catalogWriteBlocked} onclick={() => archiveTarget = product.id}>Archivar</button>
										{/if}
									{/if}
								</li>
							{/each}
						</ul>
					{/if}
				</section>
			</div>
			<p class="synthetic-notice catalog-notice">Datos ficticios y temporales. No introduzcas datos reales.</p>
			{/if}
		</main>
	{/if}
</div>
