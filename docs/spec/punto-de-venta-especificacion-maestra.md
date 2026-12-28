# Punto de Venta — Especificación maestra y hoja de ruta

**Revisión 0.4 | 2026-12-27 | Estado: diseño; existe implementación inicial no cualificada.**

Este documento consolida los requisitos del proyecto y establece una hoja de ruta incremental. Las demostraciones visuales son conceptuales, no capturas de un producto ni diseños definitivos. Los ejemplos de precios y datos de demostración son ficticios y no representan establecimientos reales.

## 0. Normas de interpretación

- REQUERIDO: decisión acordada. PREDETERMINADO: opción inicial configurable dentro de límites seguros. PROPUESTA: diseño recomendado, pendiente de aprobación/evidencia. PUERTA: prueba obligatoria antes de afirmar compatibilidad. FUTURO: preservar extensibilidad sin ampliar innecesariamente la primera versión.
- La integridad, autorización, durabilidad y exactitud comercial prevalecen sobre configuraciones visuales o comodidad. No ocultar pérdidas ni reportar estados no confirmados.
- No asumir hardware, periféricos, repositorio o permisos no verificados. Registrar decisiones, evidencia, desviaciones y bloqueos. No modificar un sistema real sin autorización.
- Construir por etapas, no intentar producir todo el sistema en una sola ejecución.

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

## 2. Terminología e invariantes

- Cuenta: entidad comercial principal, con o sin mesa; relación completa de consumo, entregas y pagos.
- Comanda: instrucciones de preparación/servicio para estación(es); subcomanda/ronda: nuevo grupo de pedidos confirmados de la misma cuenta, no corrección financiera.
- Línea: identidad estable, producto, cantidad/unidad, variante, opciones, precio histórico, actor, hora y estados.
- Venta: documento comercial histórico al finalizar cuenta/cobro. Corrección: rectificación posterior a cierre, con diferencia económica; devolución: reembolso; sustitución: reemplazo. Diferenciar cancelaciones anteriores al cobro.
- Plan de pago: distribución prevista, no evidencia de dinero recibido.
- Cuenta guardada/diferida: deuda explícitamente autorizada y liquidable después.
- Estación: área funcional; rol: plantilla de permisos; usuario: persona; dispositivo: cliente vinculado y autorizado. Jornada/caja es distinta de ciclo de cuenta.
- Existencia física, reserva previa a entrega, disponibilidad (físico menos reservas), entregado no cobrado, vendido/entregado.
- Ticket: nota de venta no fiscal. Solicitud de facturación: resumen informativo de una venta histórica destinado al responsable externo de emitir el CFDI; no constituye factura, timbrado ni prueba de emisión o envío.

Invariantes:
1. Preparación/entrega y pago son ejes independientes. Admitir prepagos, pagos parciales, rondas adicionales y deudas.
2. Importes en unidades monetarias menores enteras, no float binario como autoridad; redondeo y reparto de centavos explícitos. Moneda configurable (propuesta MXN, 2 decimales).
3. Cada operación valida permisos, estado, cantidades, precios y versión en servidor; cambio de negocio y evento durable se comprometen atómicamente. Nunca sobrescribir una cuenta completa con una copia vieja.
4. Idempotencia de reintentos y conflictos explícitos. Dos meseros agregando el mismo refresco conservan ambas adiciones; nunca duplicar preparación, reserva ni cobro.
5. Historial de cancelaciones, ajustes, correcciones, autores y tiempos preservado. Una venta pagada no se sobrescribe; consolidación visual es una proyección.
6. Preferencias no modifican permisos ni reglas operativas; no ocultar advertencias críticas obligatorias.

## 3. UX y personalización (UX-01 a UX-06)

### UX-01 — Interfaz
Responsive computadora/tablet/teléfono. Touch, ratón y teclado, atajos complementarios configurables, nunca única vía. Acciones rápidas comprensibles, menús avanzados secundarios, búsqueda de ajustes y documentación integrada offline. No copiar interfaces propietarias. Búsqueda por nombre default; códigos y escáner opcionales. Diseño visual original, accesible y legible.

### UX-02 — Paneles
Editor con módulos arrastrables (drag and drop), agregar/quitar/reordenar, alternativa botones y teclado, modo de edición separado. Presets solo plano, solo lista, ambos y orden invertido. Layout distinto por dispositivo. Vista previa interactiva de configuraciones con comandas/datos ficticios; restaurar defaults. Temas claro/oscuro/automático, colores personalizados, densidad, tamaños de texto y botones, colores de estados; mantener contraste y significado no dependiente solo de color.

### UX-03 — Capas
Restaurante: políticas globales; rol: permisos/presets; usuario: preferencias personales; dispositivo: adaptación específica. La configuración de aceptación de comandas, descuentos, caja, permisos etc. es política compartida; orden y visibilidad son preferencias. Administración habilita permisos de visibilidad y usuario elige si mostrar lo permitido.

### UX-04 — Sincronización
Servidor conserva preferencias por identidad, cliente mantiene caché versionada y aislada por usuario/dispositivo. Comprobar versión y transferir solo cambios; reflejar modificación local inmediatamente y sincronizar, tratar conflictos de forma explícita. Restaurar preferencias después de cambio de URL/IP o dispositivo. No mezclar preferencias de diferentes empleados. Invalidar datos sensibles en revocación/cierre.

### UX-05 — Accesos rápidos
Accesos configurables a categorías, productos, favoritos, filtros y agrupaciones inter-categoría (entradas de barra, comida caliente/fría, bebidas, platos fuertes). Mostrar subsecciones expandibles o listas/grid, disponibilidad física por stock reservado y estado manual de agotado cuando no se inventaría. No duplicar productos por pertenecer a varios grupos. Ocultables. Facilitar responder a clientes sin memorizar todo el menú.

### UX-06 — Acerca de Punto de Venta y transparencia
Incluir una sección accesible «Acerca de Punto de Venta» que presente la identidad del proyecto y su autoría; la versión instalada; la licencia `AGPL-3.0-only`; enlaces al repositorio oficial, a la descarga de publicaciones oficiales y al código fuente correspondiente a la versión instalada, conforme a la licencia aplicable. Indicar claramente que la distribución oficial es gratuita y distinguir el software de servicios de terceros que pueden ser de pago. La información debe poder mostrarse sin conexión a Internet; los enlaces pueden requerir conectividad al abrirse, pero su contenido identificativo no.

## 4. Servicio, mesas y cuentas

- ORD-01: consumo en mesas, para llevar, mostrador, domicilio, pedidos anticipados, preparar módulo de reservaciones futuro. Cuenta puede iniciar sin mesa; que se siente un cliente no determina modalidad.
- ORD-02: número/nombre de mesas, plano editable de una zona inicialmente, lista y estados libre/ocupada/por cobrar; extensible. Varias cuentas en mesa, unir/dividir cuentas/mesas, trasladar productos (drag/drop y alternativa accesible), cambiar mesa, asignar/desasignar después sin perder estados ni historial. No duplicar preparaciones al mover.
- ORD-03: borradores de pedido visibles opcionalmente a otros meseros/cocina (solo informativos, claramente distinguidos y no ejecutables). Confirmar y distribuir. Nuevas rondas después de platos ya entregados; cuenta permanece abierta. Configurar cuentas exclusivas/responsable/transferencia o compartidas; colaboración simultánea atómica y en tiempo real. Autor visible si admin permite y usuario desea, registro interno siempre.
- ORD-04: vista cronológica de rondas y totalizada. Agrupar solo productos idénticos en variante/personalizaciones/precio/atributos pertinentes; estados de cantidad legibles. Cancelaciones ocultas default, accesibles mediante filtro, resumen e historial.
- ORD-05: anticipados con hora, modalidad, identificación/notas, cola separada/atrás hasta ventana configurable (ej. 30 min), orden por prioridad prevista. FUTURO estimar tiempo de preparación según producto y trabajo paralelo.

## 5. Catálogo, variantes y precios

### CAT-01 — Visualización
Cinco vistas: grid texto, lista texto, lista con miniatura lateral, grid de fotos de fondo, lista de fotos de ancho completo. Categorías como tabs, desplegable u ocultas; búsqueda por nombre, filtros, orden manual/alfabético/favoritos/reciente/más o menos vendidos/no vendidos configurable. Contadores de cantidad y cuenta/carrito con total. Imágenes optimizadas locales y carga diferida.

### CAT-02 — Agregar
Pulsar + agrega con defaults válidos sin interrumpir; pulsar nombre/foto/tarjeta abre configuración. Panel, diálogo cerrable al tocar fuera, página independiente o inline configurables; no aplicar cambios no confirmados por accidente. Si elección obligatoria no tiene default válido, solicitarla. Editar unidades específicas; decrementar sin borrar líneas históricas confirmadas.

### CAT-03 — Variantes/modificadores
Preparaciones/tamaños, variantes del mismo producto o productos separados, opciones obligatorias/opcionales, defaults, quitar ingredientes, extras, sustituciones, notas libres excepcionales. Ajustes de precio positivos/negativos al vuelo con permiso y registro. No exigir recetas/costos de cada ingrediente. Capturar precio/regla/descripción aplicados para ventas históricas.

Ejemplo conceptual: permitir variantes y sustituciones, además de reglas configurables como máximo o suma de precios base, precio fijo y suplemento por combinación. Validar la regla exacta para cada negocio; no implementar un lenguaje de fórmulas arbitrarias.

### CAT-04 — Promociones
Paquetes, precio fijo por cantidad, complementos condicionados y descuentos por producto o total, como importe o porcentaje con permisos. Prioridad, acumulación y redondeo explícitos; evitar precios negativos o conflictos.

### CAT-05 — Productos gratuitos
Precio $0 con inventario opcional, registro interno/estaciones/reportes; opción de ocultar en ticket comercial al ser $0 (p. ej. vaso de agua para métricas). Nunca ocultar líneas que afecten importe.

### CAT-06 — Notas críticas
Normal/importante/crítica; advertencias de alergia visibles durante preparación y entrega, con estilo configurable pero distinguible. El software ayuda a comunicar; no garantiza ausencia de alérgenos.

## 6. Estaciones y cocina

- KIT-01: cocina, bar, meseros iniciales; bar puede compartir responsabilidades de meseros. Categoría con estación(es) por defecto y excepciones por producto; configuración comprensible. Responsabilidad compartida (una tarea completada una sola vez por cualquiera autorizado) o independientes (pasos diferentes), nunca duplicar trabajo. Estaciones especializadas futuribles.
- KIT-02: cola con vista previa de mesa/modalidad/hora/productos y detalle, borrador gris/info opcional, anticipados. Estados pendiente, en preparación, preparado y entrega al cliente por mesero/rol autorizado; transiciones agregadas coherentes a comanda/cuenta. Aceptación estricta default (no tachar antes de aceptar), automática (primera acción válida inicia), simplificada (sin aceptación explícita). Tachado, completados al final o mismo orden, confirmación de revisión/cierre o autocierre configurables. No reabrir trabajo completo con ronda nueva.
- KIT-03: vista de otras estaciones oculta, resumen minimizado, secciones expandibles o detallada de solo lectura con estados/checks. Cocina ve propias primero, meseros bebidas primero y cocina después; expansión automática al completar propias, siempre abierta/cerrada u oculta configurables. Editar ajenas solo con permiso. Filtro rápido de icono opcional y configuración completa separada con vista previa.
- KIT-04: política postconfirmación por estado: modificación directa sin aviso adicional (siempre evento), con aviso, autorización de estación/administrador, bloqueo configurable. Solicitud pendiente no retira tarea hasta decisión; notificar y resolver carreras. Registrar cancelación/autor. Propuesta default estricta en preparación, por confirmar en negocio.

## 7. Inventario y proveedores

- INV-01: seguimiento opcional por producto (default de categoría/estación opcional); bebidas contables, platillos/ingredientes no obligatorios; unidad y estado manual agotado para no inventariables.
- INV-02: borrador no reserva default; confirmación reserva atómicamente (disminuye disponibilidad, no físico); entregar consume reserva/stock físico y marca entregado no pagado; cobro solo cambia estado financiero, no descuenta otra vez. Prepago válido. Cancelación previa libera reserva, devolución solo repone si mercancía realmente reincorporada. Bloquear/advertir confirmación/permitir negativo configurables y permisos; siempre registrar operaciones. Distinguir reservado y faltante físico.
- INV-03: recepción con producto/cantidad, fecha automática ajustable con permiso, costo adquisición visible default y opcional o completado después, proveedor/nota opcionales; crear proveedor al vuelo. Comparar precios por proveedor/producto/unidad. Mermas, roturas, consumo personal, extravío, devoluciones, salidas/ajustes con motivo y actor.
- INV-04: recuento por producto/categoría/global. Ciego default: no mostrar esperado/diferencia antes del primer recuento explícito registrado, luego diferencia y revisiones auditadas. Asistido opcional: diferencia al introducir/consultar, guardar valores deliberadamente comparados, no espiar pulsaciones. Abierto opcional: esperado visible. No considerar automáticamente una corrección como fraude. Manejar movimientos concurrentes al conteo con corte temporal/reconciliación; separar recuento de ajuste autorizado.

## 8. Cobros y documentos comerciales

### PAY-01 — Cobro
Efectivo, tarjeta débito/crédito (subtipos configurables), transferencia; varios pagos mismo método, parciales y combinados; cálculo de cambio. No guardar números completos de tarjeta/CVV; terminal externa inicialmente manual. Caja principal confirma dinero recibido y finaliza venta default; mesero consulta/calcula/solicita cobro. Permisos por usuario/rol y dispositivo. Solicitud opcional; caja puede seleccionar cuenta directamente, notificar resultado.

### PAY-02 — Plan opcional
Herramienta secundaria sin estorbar el cobro habitual. Grupos arbitrarios, partes iguales, por productos/importe/%; exactamente un grupo sin valor recibe remanente automático; varios blancos deben resolverse. Mostrar faltante/excedente en % y moneda, distribuir centavos exactos. Plan no es cobro, guardar/descartar, registrar pagos por grupo o total según necesidad.

### PAY-03 — Propinas
Calculadora informativa o propina registrada voluntaria (0, % o importe), separada de ingreso comercial y por método efectivo/tarjeta/transferencia. Reparto individual, común (default cocina y meseros, bar configurable), por estación/porcentajes/número de personas incluso sin usuario. Repartir centavos exactamente. Diferenciar recepción y entrega a empleados; no duplicar salida/ingreso.

### PAY-04 — Correcciones
Historial de venta original con rondas y cierre, luego correcciones posteriores. Cada corrección conserva líneas +/- y cantidad/precio/diferencia/motivo/actor. Consolidado derivado sin borrar original. Mostrar importe corregido y diferencia a devolver/a cobrar grande default; formato con signo opcional documentado y coherente. Distinguir diferencias pendientes/liquidadas. Permisos distintos corrección, devolución, sustitución. Antes de pago son cambios a cuenta, no posventa. Reembolso no repone stock automáticamente.

### PAY-05 — Deuda
Bloquear cierre de jornada con cuentas ordinarias pendientes. Excepción explícitamente autorizada: guardar/diferir cuenta de cliente conocido o trabajador, nombre/referencia, saldo, motivo, actor y fecha; no fingir pago. Cobro futuro y reporte que distingue fecha de consumo vs pago. Pedido anticipado aún no atendido es distinto de deuda.

## 9. Caja/reportes

CASH-01: apertura con fondo inicial registrado e inmutable; ajustes por entradas/salidas con nota y categoría opcional para gastos operativos, proveedores o retiros. Separar ingreso comercial, efectivo, fondos/retiros y propinas. Economía general/nómina futura.

CASH-02: corte ciego default. Primer efectivo contado se registra antes de mostrar esperado, luego resumen/diferencia y revisiones separadas con historial. Mesero no ve acumulado por default; API y UI aplican permisos. Conciliación configurable de tarjetas (cantidad e importe de comprobantes de terminal) y transferencias (operaciones registradas); default efectivo solamente. No prometer conciliación bancaria automática. Corte muestra fondo, ingresos/método, entradas/salidas/notas, devoluciones, propinas, esperado/contado y diferencia; bloquear pendientes ordinarias.

CASH-03: panel admin modular día/semana/mes/rango: ventas método, productos más/menos vendidos y evolución, horarios, inventario, proveedores, ventas empleado (atribución compartida por resolver), descuentos y devoluciones. Default corte diario simple, demás módulos opcionales. Beneficio solo cuando costos suficientes; no confundir ingresos/ganancias. Gráficas y métricas locales acotadas/paginadas. Exportación PDF/CSV y Excel si cualifica.

## 10. Impresión y PDF (PRINT)

Impresora térmica USB, modelo por confirmar. Usar sistema de impresión Windows/spooler y ESC/POS si es compatible, adaptador Linux y pruebas reales; no escribir un driver desde cero sin necesidad. Cola id/estado/reintento, reimpresión distinguible; no hacer depender la validez de una venta de que la impresión sea correcta.

Documentos: cuenta previa; ticket comercial final con pagos/cambio/propina; cuenta de corrección previa y documento final; devolución/sustitución; comanda física de preparación como fallback de iPad. Totalización default comercial, cronológica alternativa; diseño legible según ancho y logo/nombre. Ocultar líneas $0 internas si se configuró. No son comprobantes fiscales.

**PDF requerido** para documentos apropiados (especialmente ticket de domicilio que se envía por mensaje), descargar o compartir mediante selector nativo si Web Share API admite archivos; fallback descarga manual. Sin enviar mensajes automáticamente, sin nube. Demo muestra vistas/PDF marcados SIMULACIÓN y nunca envía a impresora física.

### 10.1. Solicitudes externas de facturación (FAC-01 a FAC-05)

**FAC-01 — Flujo requerido.** Historial de ventas → seleccionar venta pagada (incluidas jornadas anteriores) → Solicitar factura / Generar reporte de facturación → elegir receptor persona física o moral → vista previa → copiar texto o compartir por WhatsApp. Permiso independiente configurable (default administrador/propietario); no exigir al mesero permisos financieros generales. Reutilizar importe de consumo, fecha, folio, pagos efectivamente registrados y correcciones liquidadas/pendientes claramente distinguidas. No alterar venta, caja, inventario ni efectuar reembolsos automáticamente. Si hay discrepancias o una corrección posterior, mostrar revisión y permitir generar una solicitud nueva vinculada a la anterior; nunca sustituir el registro original.

**FAC-02 — Reglas fiscales separadas.** El cálculo depende de un perfil fiscal explícito y confirmado para el establecimiento y de las reglas legales aplicables a cada operación. No convertir una práctica particular en regla universal ni inferir obligaciones únicamente por el tipo de cliente. Mostrar el perfil fiscal en el asistente de primer arranque y en Configuración → Facturación; permitir registrar el régimen, el tratamiento de impuestos y las tasas aplicables, o dejar el perfil pendiente de confirmación. Confirmar régimen, impuestos y retenciones con una persona responsable cualificada antes de activar el cálculo automático. Si una regla no aplica al perfil confirmado, no aplicarla ni presumir que ninguna otra retención pueda corresponder. Mantener el perfil y las reglas explícitas versionadas con su vigencia, cambios autorizados/auditados, bases fiscales históricas y aritmética exacta; no inferir régimen por tipo de cliente ni calcular sobre propinas o bases no verificadas. No asumir una tasa única ni confundir retenciones con impuestos trasladados. Sin perfil fiscal confirmado o base suficiente, mostrar revisión requerida y no emitir una cifra inventada. Los ejemplos deben usar valores ficticios y no sustituir la validación fiscal. Un importe fiscal calculado no modifica lo efectivamente pagado; cualquier diferencia comercial exige una operación posterior autorizada, separada y auditada.

**FAC-03 — Formato y canales.** Texto legible con fecha/folio opcionales, persona física/moral, total consumo, forma(s) de pago real(es): efectivo, crédito, débito, transferencia, otros configurados; no inventar subtipo desconocido. Mostrar importes por método en pagos múltiples. En la vista previa con retención aplicable: base y retención (tipo, tasa e importe en detalle de cálculo; mensaje compartido predeterminado simplificado según lo indicado a continuación), neto fiscal a pagar y, si difiere, importe efectivamente cobrado. Mensaje predeterminado para persona moral con regla aplicable: folio/fecha, tipo de persona, método(s) de pago real(es), total de consumo, «Retención del ISR» (solo importe, sin porcentaje entre paréntesis), «Importe neto a pagar» y, si difiere, importe efectivamente cobrado. El subtotal sin IVA y la tasa quedan consultables en el detalle del cálculo, no son obligatorios en el mensaje breve. En caso sin retención aplicable, omitir retención y neto redundante; mostrar total consumo y pago real cuando difiera. Si falta información fiscal, advertir revisión pendiente. Plantilla configurable de forma no engañosa; vista previa y copia offline siempre disponibles. WhatsApp: enlace oficial wa.me con texto codificado; destinatario configurado opcional (responsable de facturación) o selección del usuario. El usuario decide abrir el chat y pulsar enviar; Internet solo para compartir. No incorporar datos fiscales sensibles en el enlace por defecto; no almacenar URL con contenido personal en logs. Compartir/abrir no significa entregado, facturado ni timbrado.

**FAC-04 — Constancia de Situación Fiscal (CSF).** El PDF mencionado es normalmente la Constancia de Situación Fiscal del receptor; NO exigirla para expedir factura. El SAT identifica los datos necesarios del receptor (RFC, nombre/razón social, CP fiscal, uso CFDI, régimen fiscal). El responsable puede adjuntar voluntariamente el PDF en WhatsApp de forma manual. No almacenar PDF o información personal innecesaria ni transferir automáticamente al servidor. Un enlace wa.me solo precarga texto; no admite adjuntar PDF automáticamente. Arrastrar PDF al POS para compartirlo no es requisito inicial: si posteriormente se cualifica Web Share API para archivos/texto en contexto seguro y en dispositivos compatibles, considerar selección explícita de destino con archivo efímero local; fallback adjunto manual siempre disponible. No prometer que WhatsApp Web sea un destino de esa API. Nunca automatizar sesiones de WhatsApp Web. Demo: datos ficticios, sin abrir chats reales ni enviar documentos.

**FAC-05 — Extensibilidad.** Módulo local de solicitudes, generador de texto independiente del canal, reglas fiscales separadas del dominio de cobro y adaptador WhatsApp sin SDK/servicio backend externo. Permitir futuros adaptadores de email/otros canales y futura integración CFDI/PAC sin cambiar historial de ventas. Registrar identificador de solicitud, venta/revisión, actor, fecha, versión de regla, resultado calculado y acción de generación/copia/apertura cuando corresponda; mínimo de datos personales, protección por permisos, cifrado y política de retención. Que exista una solicitud no significa que se haya enviado ni facturado. Emisión, cancelación y timbrado CFDI quedan fuera de la primera versión. No bloquear ventas ni operación offline si WhatsApp no está disponible.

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

## 12. Cifrado en reposo — nuevo requisito crítico

SQLite estándar no cifra la base de datos. REQUERIDO: datos reales no legibles por quien solo copie archivos almacenados. No basta hashing, renombrar archivo, cifrar exclusivamente backups ni guardar una clave en claro junto a la base.

PUERTA: implementación gratuita/libre mantenida, Windows x64/x86 y Linux, preferentemente CGO=0, transacciones, durabilidad y backup cifrado. Evaluar SQLCipher Community (cifrado por páginas, posiblemente requiera CGO), alternativas VFS existentes de ncruces/go-sqlite3 (Windows 386 sin cualificación; evaluar propiedades de confidencialidad/integridad y WAL) y otras opciones mantenidas. SEE oficial es de licencia de pago, no default. No implementar cifrado/VFS propio como atajo ni confundir cifrado con autenticación de integridad.

- Clave de datos aleatoria por instalación, protegida mediante mecanismo reconocido. PROPUESTA: frase de desbloqueo del dueño al arrancar y kit de recuperación separado y protegido; alternativa comodidad usando almacén del SO (por ejemplo DPAPI Windows), con recuperación portable separada. Nunca usar PIN corto como clave de base. Decisión pendiente.
- Abrir producción solo si clave correcta y cifrado activo; fallar cerrado sin crear base nueva/destruir datos tras error de clave. No escribir secretos en config/logs/repo. Protecciones de filesystem y claves TLS separadas.
- Cifrar DB, WAL/journals, temporales/backups y artefactos sensibles conforme al riesgo y proveedor; incluir pruebas de ausencia de datos de muestra en claro en archivos persistentes relevantes. Exportaciones PDF/CSV solicitadas son legibles por diseño, informar y controlar. Restauración cifrada en otro equipo autorizado, rotación y errores de recuperación, no prometer acceso si se pierde toda clave.
- Cifrado en reposo no protege un sistema desbloqueado contra malware o un administrador autorizado que usa la app; preservar permisos y seguridad del host.
- Si no se satisface combinación cifrado+no CGO+386, reportar bloqueo y pedir decisión explícita; no relajar ninguna de ellas silenciosamente ni utilizar versiones vulnerables de forma indefinida. Gate para datos reales, no esperar al final.

## 13. Arquitectura técnica

TECH-01: Go y biblioteca estándar (net/http, crypto/tls, crypto/x509, embed, database/sql, encoding/json, log/slog) con dependencias justificadas. SQLite embebido. Svelte + TypeScript + Vite, HTML/CSS semánticos, archivos estáticos embebidos, sin SvelteKit/Node en producción. No CDN, dependencias triviales ni widgets pesados por defecto; lazy-loading, iconos y recursos locales. Soporte de navegadores de alrededor de 2020 en adelante mediante versiones reales y pruebas (no asumir Vite default). Confirmar iPadOS/Safari.

Monolito modular en un proceso, contratos por dominio/servicios de aplicación/infraestructura/API, sin dependencias circulares; adaptadores específicos de plataforma para impresión, red, rutas, almacén de claves y actualizaciones. Dominios auth/devices/catalog/tables/orders/kitchen/inventory/payments/cash/reports/printing/preferences/backup/discovery/realtime/storage; no imponer event sourcing integral ni sobreingeniería.

TECH-02: Linux amd64 principal, Windows 10 amd64 producción, Windows 386 compatibilidad requerida, Linux 386 adicional si cualifica. Cross-build temprano con GOOS/GOARCH y CGO_ENABLED=0 preferido; CPU antigua (baseline x86-64/v1 candidato). modernc.org/sqlite candidato sin CGO pero Windows/386 anunciado soportado hasta 2027-01-12 y luego retirado; ncruces/go-sqlite3 no lo incluye en matriz publicada; mattn/go-sqlite3 CGO comparador. Probar alternativas y rendimiento, no elegir solo por compilación. Excepción CGO si imprescindible requiere aprobación, sin runtimes instalados en objetivo.

TECH-03: HTTP JSON + SSE persistente candidato con HTTP/2 sobre HTTPS vs WebSocket. No polling recurrente. Benchmark comparable seis clientes, ráfagas concurrentes, reconexiones, CPU/RSS, bytes, latencia p50/p95 commit→visible. Elegir por evidencia y simplicidad. Eventos después de commit, outbox/cursor durable, reanudación Last-Event-ID o equivalente, snapshot si expiró, evitar ventana perdida snapshot/suscripción. Filtrar por identidad/permiso (incluidos eventos de caja), revalidar sesiones, colas acotadas/backpressure, reconexión sin duplicar operaciones. No implementar dos stacks productivos si uno basta.

TECH-04: esquema SQLite/migraciones centrales, claves foráneas, índices, conexiones limitadas, escrituras coordinadas y durabilidad (WAL candidato, medir HDD). Transacciones breves, no desactivar sincronización para ganar benchmarks; no DB activa en red/SMB. Datos/permiso/cálculos server como autoridad, consultas y reportes paginados, no transmitir todo en cada evento. Versionar dependencias y evaluar mantenimiento/licencias.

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

## 15. Fallos y contingencia

Si se pierde Internet: operar LAN normal. Si no hay servidor: indicar claramente desconexión/última sincronía, reconectar, recuperar snapshot/eventos. Recuperar transacciones confirmadas tras reinicio (cuentas, comandas, pagos/stock/auditoría). No mostrar una operación como realizada si no fue aceptada.

Contingencia: diseñar ids/reconciliación desde comienzo. Cache catálogo y preferencias, borradores y operaciones pendientes (Service Worker/IndexedDB cuando contexto seguro; almacenamiento navegador no garantiza permanencia). Sin servidor no se confirma comanda a cocina ni cobro definitivo; solicitud de cobro en cola y total provisional marcado. Al volver, comprobar permisos, expiración, precios, stock, cuenta/conflictos; deduplicar y resolver diferencias. Meseros desconectados no se comunican. Modo integral persistente posterior si no cualifica; recuperar conexión y núcleo durable ahora.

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

## 17. Estrategia de pruebas y rendimiento

- Linux desarrollo/estáticas/unitarias ligeras; CI GitHub Actions Linux/Windows nativo para builds e integración pesada. No Docker/QEMU/emuladores pesados locales; Wine smoke/integración en hitos, no equivale a Windows nativo. No instalar/modificar entorno del usuario sin permiso.
- Builds linux/amd64, windows/amd64, windows/386, linux/386 si cualificado; artefactos versión/arquitectura. Pruebas rutas con espacios/no ASCII, permisos, disco lleno, cierre abrupto, migraciones/restauración.
- Unitarias cálculos/estados/permisos, integración SQLite y API/eventos, e2e web responsive/accesible y concurrencia al menos seis dispositivos. Dos meseros mismo refresco, última unidad simultánea, reintento cobro, ronda después de entrega, traslado líneas, cambio post-confirmación, anticipado, alérgenos, precio/discount/plan%, abonos y cambio, corrección posventa, cuentas diferidas, inventario/corte ciego, permisos cruce perfil/estación/dispositivo, expiración/revocación, demo aislada, DB clave incorrecta, backup cifrado restaurado, actualización inválida/interrumpida, PDF/ticket coherente.
- Pruebas FAC: venta anterior, perfiles fiscales confirmados, reglas de retención sobre la base legal aplicable y no sobre importes excluidos, mensaje breve sin tasa visible por defecto, alta y modificación autorizada del perfil fiscal desde asistente/configuración, casos sin retención o perfil desconocido, descuentos/correcciones/pagos mixtos, redondeo, pago real distinto de neto, permisos, texto/copiar offline y apertura WhatsApp explícita, sin falsear envío, sin alterar movimientos de caja ni almacenar CSF por defecto.
- Medir CPU/RSS del núcleo separado de navegador/SO, tamaño binario/frontend, I/O HDD, p50/p95/p99 transacción y commit→visible, arranque/backup. Objetivo interactivo en 2GB/i3/HDD, definir presupuestos numéricos tras benchmark en fase 0, no inventar métricas ni desactivar durabilidad.
- Cualificación física final: Windows arquitectura/CPU/RAM/HDD, modelo de impresora USB, iPadOS/Safari, teléfonos Android, router, WAN desconectada, mDNS/cambio IP y certificados, interrupciones. Documentar lo no verificado.

## 18. Decisiones abiertas / gates

1. Desbloqueo de base cifrada: frase de propietario al arrancar (propuesta), kit recuperación separado y/o comodidad protegida por SO. Confirmación pendiente. Encuentra stack gratis/no CGO/x86/cifrado, sin relajar requisitos.
2. Driver SQLite definitivo, benchmark contra alternativa y mantenimiento 386.
3. Comparación SSE/WS, no existe ganador universal demostrado.
4. HTTPS privado/mDNS, confianza por dispositivo; modelo módem y navegadores; WebAuthn aplazado.
5. Hardware real, impresora y sistema operativo/arquitectura.
6. Repositorio y licencia decididos: `Leonisaurov/punto-de-venta` y `AGPL-3.0-only`. El control de firma de publicaciones oficiales sigue pendiente de diseño y cualificación.
7. Config bootstrap JSON/TOML, defaults propuestos negativa stock/modificación confirmada, redondeo y políticas de cierre específicas.
8. Reportes atribución compartida y costos; Excel si útil.
9. Diseño visual definitivo original y validado; las maquetas de conversación no son evidencia.
10. Facturación: confirmar el perfil y tratamiento fiscal del establecimiento con una persona responsable cualificada. Perfil configurable en primer arranque y administración; validar impuestos, base histórica, retenciones, redondeo y diferencia con el cobro real antes de habilitar el cálculo. Destinatario de WhatsApp configurable; adjuntos manuales inicialmente. No bloquear la operación comercial por esta decisión.

## 19. Referencias técnicas consultadas durante planificación

Fuentes de posibilidades/limitaciones, no pruebas de esta aplicación:
- https://go.dev/wiki/WindowsCrossCompiling
- https://go.dev/wiki/MinimumRequirements
- https://pkg.go.dev/embed
- https://pkg.go.dev/net/http
- https://www.sqlite.org/wal.html
- https://www.sqlite.org/backup.html
- https://pkg.go.dev/modernc.org/sqlite
- https://github.com/ncruces/go-sqlite3/wiki/Support-matrix
- https://www.zetetic.net/sqlcipher/about/
- https://www.sqlite.org/purchase/see
- https://pkg.go.dev/github.com/ncruces/go-sqlite3/vfs/adiantum
- https://learn.microsoft.com/en-us/windows/win32/api/dpapi/nf-dpapi-cryptprotectdata
- https://svelte.dev/docs/svelte/overview
- https://vite.dev/guide/build
- https://developer.mozilla.org/en-US/docs/Web/API/Server-sent_events/Using_server-sent_events
- https://www.rfc-editor.org/rfc/rfc8766.html
- https://source.android.com/docs/core/ota/modular-system/dns-resolver
- https://support.apple.com/en-us/102390
- https://developer.mozilla.org/en-US/docs/Web/Security/Defenses/Secure_Contexts
- https://developer.mozilla.org/en-US/docs/Web/API/Storage_API/Storage_quotas_and_eviction_criteria
- https://cheatsheetseries.owasp.org/cheatsheets/Password_Storage_Cheat_Sheet.html
- https://cheatsheetseries.owasp.org/cheatsheets/Authentication_Cheat_Sheet.html
- https://docs.github.com/en/rest/releases/releases
- https://docs.github.com/en/code-security/concepts/supply-chain-security/immutable-releases
- https://pkg.go.dev/crypto/ed25519
- https://learn.microsoft.com/windows/apps/package-and-deploy/smartscreen-reputation
- https://developer.mozilla.org/en-US/docs/Web/API/Web_Share_API

Referencias fiscales y de comunicación para FAC (consultadas 2026-12-27):
- https://wwwmatnp.sat.gob.mx/articulo/58780/articulo-113-e
- https://wwwmat.sat.gob.mx/articulo/59511/articulo-113-j
- https://wwwmat.sat.gob.mx/articulo/19848/articulo-1
- https://www.sat.gob.mx/minisitio/Factura/solicita_consideraciones.htm
- https://faq.whatsapp.com/5913398998672934

**Fin.** Antes de producir código funcional de todo el proyecto, ejecutar una fase de fundación y decisiones técnicas verificables.
