# Punto de Venta

Punto de Venta es un proyecto de software libre para operación local de restaurantes. Su distribución oficial es gratuita y se publica bajo la licencia `AGPL-3.0-only`; se permite el uso personal y comercial de acuerdo con esa licencia.

- Repositorio oficial: <https://github.com/Leonisaurov/punto-de-venta>
- Publicaciones oficiales: <https://github.com/Leonisaurov/punto-de-venta/releases>

Las publicaciones y actualizaciones oficiales serán gratuitas. No se requiere una suscripción, cuenta externa ni servicio comercial para usar el software. Proveedores independientes pueden cobrar por servicios propios; consulta [COMMERCIAL-POLICY.md](COMMERCIAL-POLICY.md).

## Modo demo

Antes de iniciarlo por primera vez, compila los activos frontend con los pasos de «Construir la aplicación».

El modo debe indicarse explícitamente y solo acepta una dirección IP loopback:

```sh
go run ./cmd/punto -mode=demo
```

El servidor escucha por defecto en `127.0.0.1:8080` y expone:

- `GET /healthz` — estado básico del proceso.
- `GET /version` — versión compilada (por ahora `dev`).
- `GET /` — interfaz Svelte mínima, servida desde los activos integrados en el ejecutable.

Este servidor usa HTTP sin TLS solo en modo demo y loopback. La interfaz muestra el estado real de `/healthz` y la versión de `/version`; no implementa usuarios, permisos, ventas, persistencia, SQLite, cifrado ni facturación. No uses datos reales ni lo expongas a la red. No existe un modo de producción ni un fallback de almacenamiento en texto claro.

## Construir la aplicación

Node.js y npm solo se necesitan para validar y compilar el frontend durante el desarrollo. Desde la raíz del repositorio:

```sh
cd internal/webui
npm ci
npm run check
npm run build
cd ../..
go test ./...
go build -o punto-de-venta ./cmd/punto
```

`internal/webui/dist/site` es salida generada por Vite y queda integrada en el ejecutable mediante `go:embed`; al ejecutarlo no necesita Node.js, el código fuente del frontend, un servidor web separado ni conexión a Internet. El lockfile versionado fija las dependencias de desarrollo.

El cifrado compatible con Windows amd64/386, TLS local confiable, recuperación de datos, autorización y migraciones siguen siendo requisitos y puertas de calificación pendientes según la especificación maestra. La interfaz inicial no implica que esas capacidades estén implementadas.

## Licencia

Identificador SPDX: `AGPL-3.0-only`. Consulta el texto completo en [LICENSE](LICENSE). Se puede descargar, instalar, estudiar, modificar, redistribuir y usar el software en establecimientos comerciales conforme a la licencia. Las tarifas por servicios independientes no son un requisito para obtener o usar la distribución oficial.
