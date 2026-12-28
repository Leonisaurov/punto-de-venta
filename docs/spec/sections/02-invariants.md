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

