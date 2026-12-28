## 14. Instalación, configuración, demostración y mantenimiento

### OPS-01 — Portable
Punto de Venta.exe de consola, acceso directo, doble clic arranca servidor/DB/mDNS y abre navegador habitual automáticamente, login. Estado básico/URL y QR opcional consola; QR/dispositivos/diagnósticos/seguridad/respaldos en panel web. Cerrar navegador no detiene; consola Ctrl+C/detención autorizada realiza apagado limpio; no autoarranque ni servicios ocultos default. Dispositivo principal identificado, no login admin implícito.

Datos default en directorio writable junto al ejecutable, ubicación personalizada; preservar backups/config/logs/certificados protegidos. Instalador ligero/acceso directo opcional futuro. No firma comercial obligatoria, advertencias SmartScreen posibles, publicar sumas verificables y firma interna; no deshabilitar protecciones del SO. Firma de código y CA HTTPS son independientes.

### OPS-02 — Primer arranque
Asistente conciso: nombre/logo/tema, cuenta dueño, clave/recuperación cuando se decida, moneda, perfil fiscal opcional (régimen, IVA y regla de retención de acuerdo con FAC-02, confirmación explícita o pendiente; editable después por administración), mesas, estaciones, métodos, impresora/prueba, red y confianza de clientes, datos/ruta backup y primer respaldo. Omitir no esencial, completar luego, sin credencial default. Ayuda offline y diagnósticos legibles.

### OPS-03 — Paridad de configuración manual
Todo ajuste configurable accesible por UI. Alternativa técnica vía archivo/esquema legible, documentado, versionado, validado: bootstrap instalaciones, reglas negocio, roles permitidos, defaults/layout/métodos y export/import. Un único modelo y validación, precedencia explícita, aplicación atómica, autorizada y auditada; conservar última config válida, informar si exige reinicio. No guardar secretos en archivos textuales ni tratar ventas/pagos/historial como configuración editable; no saltar permisos/validación. Propuesta archivo mínimo bootstrap JSON o TOML y import/export versionado de ajustes del negocio.

### OPS-04 — Demo
Entorno aislado con DB/identidad/config/sesiones/colas independientes, productos/mesas/usuarios/comandas/caja ficticios y reset. Realizar todos los flujos simulados, experimentar preferencias, reportes y PDFs con marca DEMO. No tocar producción, imprimir física, cobrar externo ni usar secretos/datos del negocio. Evidencia de aislamiento incluso tras reinicio.

### OPS-05 — Backups
Automático diario y manual, ruta/retención configurable (USB/otro disco), verificación y aviso de fallo, restauración guiada. Copia consistente con cuentas abiertas usando API/función del driver de cifrado cualificada, no copiar .sqlite activo solamente. Publicar tras verificar, no borrar último respaldo válido tras fallo. Backup pre-migración/update. Incluir DB/config/activos y recuperación protegida; claves privadas nunca exportadas en claro. Probar restore aislado y en otro equipo autorizado, proteger datos actuales antes de reemplazo. Mientras servidor funciona, sin tarea residente.

### OPS-06 — GitHub Releases
Consultar nueva versión cuando hay Internet (sin credencial de usuario para repo público), notificar y pedir confirmación de propietario; no bloquear ventas sin Internet ni enviar datos del negocio. Publicación estable para la arquitectura correcta; prerelease opt-in.

PROPUESTA: manifiesto firmado Ed25519 con versión/arquitectura/hash SHA-256/tamaño/compatibilidad schema validado por clave pública anclada al binario; firma propia sin licencia Authenticode. Clave privada protegida y rotación definida; releases inmutables/atestación si disponible. Hash junto al asset sin autenticidad independiente insuficiente. Verificar origen, manifiesto/asset y anti-downgrade/replay, fallo cerrado.

Descargar a staging, verificar, obtener aprobación, parada de mantenimiento sin operaciones en curso, backup verificado, sustituir de manera recuperable (helper temporal en Windows si necesario, no residente), reiniciar y migrar transaccionalmente, validar antes de declarar éxito. Ante corte eléctrico/espacio insuficiente/firma errónea/bloqueo/migración fallida conservar estado anterior compatible. No restaurar snapshot antiguo si se registraron nuevas ventas sin reconciliación explícita. Importar actualización manual verificada alternativa. No instalar silenciosamente.

