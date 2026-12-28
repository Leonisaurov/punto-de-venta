## 11. Autenticación, permisos, dispositivos y LAN

### SEC-01 — Roles
Dueño, administrador (distinto del dueño), cajero, mesero, cocina, bar. Editar/crear/desactivar roles dentro de límites; permisos heredados por usuario con heredar/permitir/denegar y efectivo explicado. Privilegios reservados dueño; no autoescalamiento. Distintos dispositivos/roles/personas. Perfiles compartidos limitados; no atribuir a una persona real si solo se conoce un perfil.

### SEC-02 — Credenciales/sesión
QR diario desde computadora con invitación temporal revocable, no token universal de negocio; después identidad propia. Contraseña default, PIN 4/5 u otra longitud y patrón opcionales según política, acceso sin identidad individual únicamente restringido y consciente. Métodos de bajo espacio de búsqueda con límites de intentos y rol/dispositivo limitado; operaciones privilegiadas requieren identificación fuerte. Hash adaptativo/sal única (Argon2id candidato, parámetros medidos y admisión limitada en equipo 2 GB), no contraseñas en claro ni hash reutilizable enviado como credencial. TLS, cookies de sesión protegidas, CSRF/validación origen, expiración absoluta/inactividad y fin jornada. Admin limita máximo, usuario puede restringir más. Revocar sesiones, ver dispositivos/inicio/actividad, simultaneidad permitida y notificación/registro opcional. No tratar señal de anomalía como prueba.

### SEC-03 — Dispositivos
Computadora principal identificada, no administra automáticamente sin autenticación. iPad dedicado con credencial persistente revocable, permisos de cocina y opciones de acceso automático restringido, PIN de estación o usuario individual. Preferencias del dispositivo en servidor. Si se pierde almacenamiento o cambia origen, volver a vincular/recuperar; no usar IP o MAC como credencial. Icono web en pantalla de inicio/Acceso guiado opcionales, sin IPA.

### NET-01 — Descubrimiento
mDNS de nombre estable único por instalación como candidato (punto-de-venta-<id>.local), resolver con sistema/navegador, no enviar multicast desde Web Worker convencional. Reserva DHCP alternativa, QR con dirección actual fallback. Certificado válido para URL utilizada. LAN autorizada, firewall, sin reenvío público. Integrar descubrimiento en propio proceso. Las opciones LAN/DHCP/aislamiento dependen del router; probar el modelo efectivo, teléfonos y iPad, cambios de IP/reinicio, WAN desconectada y aislamiento. No modificar el router hasta necesidad/prueba.

### NET-02 — TLS
Autoridad privada única por instalación, material criptográfico (no organización ni daemon), clave protegida, certificado servidor con nombre/IP válido, rotación y enrolamiento explícito de raíz/huella confiable en dispositivo. Sin necesidad de contratar dominio ni Let's Encrypt. iPadOS exige habilitar confianza manual. Certificado no confiable/advertencia solo modo diagnóstico/demostración: no equivale en autenticidad ni garantiza Service Worker; no operar datos reales por HTTP o saltar validación como fallback. Probar TLS y contexto seguro Safari/Android, nombre/IP y confianza. WebAuthn/passkeys futuro.

