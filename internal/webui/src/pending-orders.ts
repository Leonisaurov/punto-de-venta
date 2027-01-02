export type OrdersClientContext = { actor_id: string; installation_id: string };
export type PendingOrder = { actor_id: string; installation_id: string; body: Record<string, unknown>; disposition?: "version_conflict"; preparation_station_id?: string };

const databaseName = "punto-de-venta-synthetic-pending-v1";
const storeName = "commands";

function openDatabase(): Promise<IDBDatabase> {
	return new Promise((resolve, reject) => {
		if (!("indexedDB" in globalThis)) return reject(new Error("IndexedDB unavailable"));
		const request = indexedDB.open(databaseName, 2);
		request.onupgradeneeded = () => {
			const database = request.result;
			const store = database.objectStoreNames.contains(storeName)
				? request.transaction!.objectStore(storeName)
				: database.createObjectStore(storeName);
			if (!store.indexNames.contains("actor-installation")) store.createIndex("actor-installation", ["actor_id", "installation_id"]);
		};
		request.onsuccess = () => resolve(request.result);
		request.onerror = () => reject(request.error ?? new Error("IndexedDB failed"));
	});
}

async function transaction<T>(mode: IDBTransactionMode, run: (store: IDBObjectStore) => IDBRequest<T>): Promise<T> {
	const database = await openDatabase();
	return new Promise((resolve, reject) => {
		const tx = database.transaction(storeName, mode);
		const request = run(tx.objectStore(storeName));
		let result: T;
		request.onsuccess = () => { result = request.result; };
		request.onerror = () => reject(request.error ?? new Error("IndexedDB request failed"));
		tx.oncomplete = () => { database.close(); resolve(result); };
		tx.onabort = tx.onerror = () => { database.close(); reject(tx.error ?? new Error("IndexedDB transaction failed")); };
	});
}

export function loadPendingOrder(): Promise<PendingOrder | undefined> {
	return transaction("readonly", store => store.get("order")) as Promise<PendingOrder | undefined>;
}

// Conditional write/delete share a readwrite transaction, so concurrent tabs
// cannot overwrite another intent or clear a newer one with an old response.
async function changePendingOrder(
	update: (current: PendingOrder | undefined, store: IDBObjectStore) => boolean,
	slot = "order",
): Promise<boolean> {
	const database = await openDatabase();
	return new Promise((resolve, reject) => {
		const tx = database.transaction(storeName, "readwrite");
		const store = tx.objectStore(storeName);
		const request = store.get(slot);
		let changed = false;
		request.onsuccess = () => {
			try { changed = update(request.result as PendingOrder | undefined, store); }
			catch (error) { tx.abort(); reject(error); }
		};
		tx.oncomplete = () => { database.close(); resolve(changed); };
		tx.onabort = tx.onerror = () => { database.close(); reject(tx.error ?? new Error("IndexedDB transaction failed")); };
	});
}

export function savePendingOrder(value: PendingOrder): Promise<boolean> {
	return changePendingOrder((current, store) => {
		if (current !== undefined) return false;
		store.add(value, "order");
		return true;
	});
}

export function clearPendingOrder(expected: PendingOrder): Promise<boolean> {
	return changePendingOrder((current, store) => {
		if (!current || current.actor_id !== expected.actor_id ||
			current.installation_id !== expected.installation_id ||
			current.body.idempotency_key !== expected.body.idempotency_key) return false;
		store.delete("order");
		return true;
	});
}

export function markPendingOrderConflict(expected: PendingOrder): Promise<boolean> {
	return changePendingOrder((current, store) => {
		if (!current || current.actor_id !== expected.actor_id || current.installation_id !== expected.installation_id ||
			current.body.idempotency_key !== expected.body.idempotency_key) return false;
		store.put({ ...current, disposition: "version_conflict" }, "order");
		return true;
	});
}

function preparationSlot(taskID: string): string { return `preparation:${taskID}`; }
export function loadPendingPreparation(taskID: string): Promise<PendingOrder | undefined> {
	return transaction("readonly", store => store.get(preparationSlot(taskID))) as Promise<PendingOrder | undefined>;
}
export type PendingPreparationIntent = { task_id: string; entry: PendingOrder };
export async function listPendingPreparations(actorID: string, installationID: string): Promise<PendingPreparationIntent[]> {
	const database = await openDatabase();
	return new Promise((resolve, reject) => {
		const tx = database.transaction(storeName, "readonly");
		const store = tx.objectStore(storeName);
		const cursorRequest = store.index("actor-installation").openCursor(IDBKeyRange.only([actorID, installationID]));
		const result: PendingPreparationIntent[] = [];
		cursorRequest.onsuccess = () => {
			const cursor = cursorRequest.result;
			if (!cursor) { result.sort((a, b) => a.task_id.localeCompare(b.task_id)); return; }
			const key = cursor.primaryKey;
			const entry = cursor.value as PendingOrder;
			const taskID = typeof key === "string" && key.startsWith("preparation:") ? key.slice("preparation:".length) : "";
			if (taskID && entry.body?.operation === "preparation.task.transition" && entry.body.task_id === taskID &&
				typeof entry.body.idempotency_key === "string" && typeof entry.body.expected_task_version === "string" &&
				(entry.body.next_state === "in_progress" || entry.body.next_state === "prepared")) result.push({ task_id: taskID, entry });
			cursor.continue();
		};
		tx.oncomplete = () => { database.close(); resolve(result); };
		tx.onabort = tx.onerror = () => { database.close(); reject(tx.error ?? new Error("IndexedDB transaction failed")); };
		cursorRequest.onerror = () => tx.abort();
	});
}
export function savePendingPreparation(taskID: string, value: PendingOrder): Promise<boolean> {
	return changePendingOrder((current, store) => {
		if (current !== undefined) return false;
		store.add(value, preparationSlot(taskID));
		return true;
	}, preparationSlot(taskID));
}
export function clearPendingPreparation(taskID: string, expected: PendingOrder): Promise<boolean> {
	return changePendingOrder((current, store) => {
		if (!current || current.actor_id !== expected.actor_id || current.installation_id !== expected.installation_id ||
			current.body.idempotency_key !== expected.body.idempotency_key) return false;
		store.delete(preparationSlot(taskID));
		return true;
	}, preparationSlot(taskID));
}
export function markPendingPreparationConflict(taskID: string, expected: PendingOrder): Promise<boolean> {
	return changePendingOrder((current, store) => {
		if (!current || current.actor_id !== expected.actor_id || current.installation_id !== expected.installation_id ||
			current.body.idempotency_key !== expected.body.idempotency_key) return false;
		store.put({ ...current, disposition: "version_conflict" }, preparationSlot(taskID));
		return true;
	}, preparationSlot(taskID));
}

// Distinct slot: a catalog intent cannot replace an account intent, or vice versa.
export function loadPendingCatalog(): Promise<PendingOrder | undefined> {
 return transaction("readonly", store => store.get("catalog")) as Promise<PendingOrder | undefined>;
}
export function savePendingCatalog(value: PendingOrder): Promise<boolean> {
 return changePendingOrder((current, store) => {
  if (current !== undefined) return false;
  store.add(value, "catalog"); return true;
 }, "catalog");
}
export function clearPendingCatalog(expected: PendingOrder): Promise<boolean> {
 return changePendingOrder((current, store) => {
  if (!current || current.actor_id !== expected.actor_id || current.installation_id !== expected.installation_id ||
   current.body.idempotency_key !== expected.body.idempotency_key) return false;
  store.delete("catalog"); return true;
 }, "catalog");
}
