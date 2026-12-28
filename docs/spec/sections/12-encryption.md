## 12. Cifrado en reposo — nuevo requisito crítico

SQLite estándar no cifra la base de datos. REQUERIDO: datos reales no legibles por quien solo copie archivos almacenados. No basta hashing, renombrar archivo, cifrar exclusivamente backups ni guardar una clave en claro junto a la base.

PUERTA: implementación gratuita/libre mantenida, Windows x64/x86 y Linux, preferentemente CGO=0, transacciones, durabilidad y backup cifrado. Evaluar SQLCipher Community (cifrado por páginas, posiblemente requiera CGO), alternativas VFS existentes de ncruces/go-sqlite3 (Windows 386 sin cualificación; evaluar propiedades de confidencialidad/integridad y WAL) y otras opciones mantenidas. SEE oficial es de licencia de pago, no default. No implementar cifrado/VFS propio como atajo ni confundir cifrado con autenticación de integridad.

- Clave de datos aleatoria por instalación, protegida mediante mecanismo reconocido. PROPUESTA: frase de desbloqueo del dueño al arrancar y kit de recuperación separado y protegido; alternativa comodidad usando almacén del SO (por ejemplo DPAPI Windows), con recuperación portable separada. Nunca usar PIN corto como clave de base. Decisión pendiente.
- Abrir producción solo si clave correcta y cifrado activo; fallar cerrado sin crear base nueva/destruir datos tras error de clave. No escribir secretos en config/logs/repo. Protecciones de filesystem y claves TLS separadas.
- Cifrar DB, WAL/journals, temporales/backups y artefactos sensibles conforme al riesgo y proveedor; incluir pruebas de ausencia de datos de muestra en claro en archivos persistentes relevantes. Exportaciones PDF/CSV solicitadas son legibles por diseño, informar y controlar. Restauración cifrada en otro equipo autorizado, rotación y errores de recuperación, no prometer acceso si se pierde toda clave.
- Cifrado en reposo no protege un sistema desbloqueado contra malware o un administrador autorizado que usa la app; preservar permisos y seguridad del host.
- Si no se satisface combinación cifrado+no CGO+386, reportar bloqueo y pedir decisión explícita; no relajar ninguna de ellas silenciosamente ni utilizar versiones vulnerables de forma indefinida. Gate para datos reales, no esperar al final.

