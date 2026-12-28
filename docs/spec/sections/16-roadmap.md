## 16. Hoja de ruta

| Fase | Entregable | Puerta |
|---|---|---|
| 0 — Fundación y pruebas técnicas | Identificar entorno/repo, prototipos acotados Go+web, drivers/cifrado/x86, TLS/mDNS, SSE/WS, impresión/PDF, navegadores y presupuesto rendimiento. | Informe reproducible y decisiones verificadas; bloqueos explícitos. |
| 1 — Núcleo durable | CLI, Go modular, schema/migraciones, autorización base, config, frontend shell, idempotencia, backup inicial/demo aislado. | Linux, cross-build x64/x86, recuperación e integridad; cifrado seleccionado o bloqueo. |
| 2 — Operación comercial | Mesas, cuentas, catálogo/modificadores, promos, rondas, estaciones, eventos. | Flujo multiusuario coherente y filtrado/autorizado. |
| 3 — Inventario | Reservas/entregas, recepciones, negativos, inventariado, proveedor/merma. | Sin pérdida/doble decremento, recuentos concurrentes y permisos. |
| 4 — Caja y venta | Cobro/planes/propinas/deudas/correcciones/devoluciones/sustituciones, fondo/movimientos/corte. | Centavos exactos, reintentos seguros, conciliación/historial. |
| 5 — Experiencia | Drag/drop, temas/prefs, help, QR/dispositivos, panel/admin, PDFs/impresión, solicitudes de facturación externas, demo. | UX desktop/touch/móvil, aislamiento demo, solicitud reproducible sin tocar venta ni caja; automatismo fiscal solo con perfil validado. |
| 6 — Operación segura | Cifrado/llaves, backups/restore, actualizador, HTTPS/mDNS, reportes. | Fail-closed, backups cifrados y recuperación; sin WAN. |
| 7 — Cualificación | Linux/Wine/Windows CI/real, hardware negocio, manual portable, release. | Todos gates críticos; no producción sin evidencia. |
| Futuro | Contingencia avanzada, WebAuthn, reservas, finanzas/recetas/clientes nativos, emisión CFDI y canales de facturación adicionales. | Extensiones sin romper contratos. |

Investigar cifrado, 386 y HTTPS en fase 0, no postergar incertidumbres hasta fase 6; fase 6 consolida producto. Pueden solaparse tareas con justificación, no ampliar alcance sin aprobación. No iniciar implementación de todas las funciones a la vez.

