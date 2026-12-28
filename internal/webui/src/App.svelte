<script lang="ts">
	import { onMount } from "svelte";

	type EstadoServidor = "comprobando" | "disponible" | "sin-conexion";
	type HealthResponse = { status: "ok" };
	type VersionResponse = { version: string };

	let estado = $state<EstadoServidor>("comprobando");
	let version = $state("Consultando…");
	let etiquetaEstado = $derived(
		estado === "comprobando"
			? "Comprobando conexión local"
			: estado === "disponible"
				? "Servidor disponible"
				: "Sin conexión con el servidor",
	);

	function isHealthResponse(value: unknown): value is HealthResponse {
		return (
			typeof value === "object" &&
			value !== null &&
			"status" in value &&
			value.status === "ok"
		);
	}

	function isVersionResponse(value: unknown): value is VersionResponse {
		return (
			typeof value === "object" &&
			value !== null &&
			"version" in value &&
			typeof value.version === "string" &&
			value.version.length > 0
		);
	}

	onMount(() => {
		let activo = true;

		async function consultarServidor(): Promise<void> {
			try {
				const [healthResponse, versionResponse] = await Promise.all([
					fetch("/healthz", { cache: "no-store" }),
					fetch("/version", { cache: "no-store" }),
				]);

				if (!healthResponse.ok || !versionResponse.ok) {
					throw new Error("El servidor local no respondió correctamente.");
				}

				const [health, installedVersion]: [unknown, unknown] = await Promise.all([
					healthResponse.json(),
					versionResponse.json(),
				]);

				if (!isHealthResponse(health) || !isVersionResponse(installedVersion)) {
					throw new Error("La respuesta del servidor local no es válida.");
				}

				if (activo) {
					version = installedVersion.version;
					estado = "disponible";
				}
			} catch {
				if (activo) {
					version = "No disponible";
					estado = "sin-conexion";
				}
			}
		}

		void consultarServidor();
		return () => {
			activo = false;
		};
	});
</script>

<div class="page-shell">
	<header class="site-header">
		<p class="brand">
			<span class="brand-mark" aria-hidden="true">PV</span>
			<span>Punto de Venta</span>
		</p>
		<p class="environment">Entorno de demostración</p>
	</header>

	<main>
		<section class="opening" aria-labelledby="page-title">
			<div class="introduction">
				<p class="eyebrow">Software local para restaurantes</p>
				<h1 id="page-title">Punto de Venta</h1>
				<p class="lede">Una base técnica para un servicio local.</p>
				<p class="notice">
					Este primer demo valida la interfaz y el servidor. Aún no administra
					ventas, comandas ni inventario.
				</p>
			</div>

			<section class="status-panel" aria-labelledby="status-title">
				<p class="panel-kicker">Estado del servicio</p>
				<h2 id="status-title">Servidor local</h2>
				<p
					class="status-line"
					class:available={estado === "disponible"}
					class:unavailable={estado === "sin-conexion"}
					role="status"
					aria-live="polite"
					aria-atomic="true"
				>
					<span class="status-dot" aria-hidden="true"></span>
					{etiquetaEstado}
				</p>
				<dl class="version-row">
					<div>
						<dt>Versión instalada</dt>
						<dd>{version}</dd>
					</div>
				</dl>
			</section>
		</section>
	</main>

	<footer class="site-footer">
		<p>Modo demostración · disponible solo en este equipo</p>
	</footer>
</div>
