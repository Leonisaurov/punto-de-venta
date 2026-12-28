## 15. Fallos y contingencia

Si se pierde Internet: operar LAN normal. Si no hay servidor: indicar claramente desconexión/última sincronía, reconectar, recuperar snapshot/eventos. Recuperar transacciones confirmadas tras reinicio (cuentas, comandas, pagos/stock/auditoría). No mostrar una operación como realizada si no fue aceptada.

Contingencia: diseñar ids/reconciliación desde comienzo. Cache catálogo y preferencias, borradores y operaciones pendientes (Service Worker/IndexedDB cuando contexto seguro; almacenamiento navegador no garantiza permanencia). Sin servidor no se confirma comanda a cocina ni cobro definitivo; solicitud de cobro en cola y total provisional marcado. Al volver, comprobar permisos, expiración, precios, stock, cuenta/conflictos; deduplicar y resolver diferencias. Meseros desconectados no se comunican. Modo integral persistente posterior si no cualifica; recuperar conexión y núcleo durable ahora.

