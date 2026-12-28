# Punto de Venta

Punto de Venta es un proyecto de software libre para operación local de restaurantes. Su distribución oficial es gratuita y se publica bajo la licencia `AGPL-3.0-only`; se permite el uso personal y comercial de acuerdo con esa licencia.

- Repositorio oficial: <https://github.com/Leonisaurov/punto-de-venta>
- Publicaciones oficiales: <https://github.com/Leonisaurov/punto-de-venta/releases>

Las publicaciones y actualizaciones oficiales serán gratuitas. No se requiere una suscripción, cuenta externa ni servicio comercial para usar el software. Proveedores independientes pueden cobrar por servicios propios; consulta [COMMERCIAL-POLICY.md](COMMERCIAL-POLICY.md).

## Modo demo

El modo debe indicarse explícitamente y solo acepta una dirección IP loopback:

```sh
go run ./cmd/punto -mode=demo
```

El servidor escucha por defecto en `127.0.0.1:8080` y expone:

- `GET /healthz` — estado básico del proceso.
- `GET /version` — versión compilada (por ahora `dev`).

Este servidor usa HTTP sin TLS solo en modo demo y loopback. No implementa usuarios, permisos, ventas, persistencia, SQLite, cifrado, facturación ni una interfaz Svelte; no uses datos reales ni lo expongas a la red. No existe un modo de producción ni un fallback de almacenamiento en texto claro.

El cifrado compatible con Windows amd64/386, TLS local confiable, recuperación de datos, autorización, migraciones y empaquetado Svelte siguen siendo requisitos y puertas de calificación pendientes según la especificación maestra.

## Licencia

Identificador SPDX: `AGPL-3.0-only`. Consulta el texto completo en [LICENSE](LICENSE). Se puede descargar, instalar, estudiar, modificar, redistribuir y usar el software en establecimientos comerciales conforme a la licencia. Las tarifas por servicios independientes no son un requisito para obtener o usar la distribución oficial.
