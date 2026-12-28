## 1. Visión y alcance

Punto de venta de restaurante local, autónomo, multiplataforma. Una computadora principal Windows 10 de recursos limitados (estimación no verificada: unos 2 GB RAM, Intel Core i3, HDD); hasta unos cinco teléfonos de meseros, un iPad dedicado a cocina y el navegador de caja/administración. Sin límite comercial arbitrario de conexiones, aunque deben existir límites técnicos de seguridad y capacidad.

Principios:
- Las operaciones habituales requieren pocas pulsaciones; las excepciones y configuraciones avanzadas no estorban.
- Evitar fricciones comunes en sistemas de punto de venta: búsqueda limitada a códigos, acciones ambiguas o alejadas, atajos de teclado obligatorios, descuentos difíciles de encontrar, flujos que interrumpen la venta y documentación externa innecesaria.
- Fuente de verdad única; sincronización en tiempo real; datos, reglas, permisos y transacciones en el núcleo.
- Operación sin Internet, sin nube, CDN, suscripciones obligatorias, telemetría, puertos públicos ni servicios residentes. Un solo ejecutable/proceso principal con recursos web embebidos, datos persistentes separados.
- Arquitectura modular y extensible sin microservicios, Electron, Docker, servidores SQL independientes ni Node.js de producción. No trasladar abstracciones de ingeniería al usuario.
- Desarrollo desde Linux, Windows 10 objetivo, pruebas Wine y CI nativo. Priorizar RAM/CPU/I/O bajos sin reducir durabilidad.

Primera versión: catálogo/modificadores/promociones, mesas/cuentas/modalidades, comandas/estaciones, roles/dispositivos, tiempo real, inventario, caja/cobros/correcciones/deudas, propinas, PDF/tickets, solicitudes externas de facturación (no CFDI), reportes, personalización/ayuda, instalación portable, demo, respaldos, HTTPS confiable, cifrado en reposo y actualización opcional desde GitHub.

FUTURO: clientes nativos Android/escritorio/iOS; reservas avanzadas; recetas/ingredientes y costos de producción; nóminas, fondos/sobres y contabilidad integral; estaciones especializadas; WebAuthn/passkeys/biometría y automatización externa de certificados; estimación de tiempos por producto; offline persistente integral si no se cualifica inicialmente; integraciones con terminales, otros canales de comunicación y emisión fiscal directa (CFDI), sujeta a diseño y cualificación legal específicos. Contemplar extensiones de datos y contratos sin imponerlas al MVP.

