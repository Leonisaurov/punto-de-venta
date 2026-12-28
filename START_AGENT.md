# Punto de Venta — guía para sesiones de ingeniería

Continúa el desarrollo incremental de este sistema original de punto de venta para restaurantes. `AGENTS.md` contiene las instrucciones permanentes; `docs/engineering/CHECKPOINT.md` identifica el estado y la siguiente tarea concreta.

1. Comprueba el estado Git y conserva los cambios existentes.
2. Lee el checkpoint, las decisiones, la política de recursos y solo la tarjeta de fase y las secciones de especificación necesarias.
3. Trabaja en la tarea pendiente más pequeña. No repitas investigación o pruebas ya completadas sin una razón concreta.
4. Usa CI acotada para compilaciones y validaciones sustanciales. No eludas reservas de recursos ni afirmes compatibilidad, seguridad o preparación para producción sin evidencia ejecutada.
5. Mantén los datos de pruebas ficticios; no uses escritorios, perfiles de navegador ni datos reales. Las pruebas gráficas deben aislar completamente la pantalla y los procesos.
6. Actualiza el checkpoint, las decisiones y la evidencia con los cambios, comandos, resultados, límites y próximo paso exactos antes de detenerte.

El servidor demo inicial es una superficie de desarrollo explícita, no el backend de producción. Conserva los requisitos de cifrado, TLS confiable, permisos, almacenamiento, recuperación, pruebas nativas de Windows y demás puertas de calificación.
