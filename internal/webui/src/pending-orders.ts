export type OrdersClientContext = { actor_id: string; installation_id: string };
export type PendingOrder = { actor_id: string; installation_id: string; body: Record<string, unknown> };

const databaseName = "punto-de-venta-synthetic-pending-v1";
const storeName = "commands";

function openDatabase(): Promise<IDBDatabase> {
	return new Promise((resolve, reject) => {
		if (!("indexedDB" in globalThis)) return reject(new Error("IndexedDB unavailable"));
		const request = indexedDB.open(databaseName, 1);
		request.onupgradeneeded = () => request.result.createObjectStore(storeName);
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

export async function savePendingOrder(value: PendingOrder): Promise<void> {
	await transaction("readwrite", store => store.put(value, "order"));
}

export async function clearPendingOrder(): Promise<void> {
	await transaction("readwrite", store => store.delete("order"));
}
