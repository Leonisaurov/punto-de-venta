# Punto de Venta — guía de inicio

El proyecto contiene la especificación maestra en español (revisión 0.4), sus secciones generadas, instrucciones de ingeniería y una implementación inicial del servidor de demostración en Go. No representa todavía un producto completo ni acredita compatibilidad o preparación para producción.

## Continuidad del trabajo

1. Lee `AGENTS.md`, `docs/engineering/CHECKPOINT.md` y `docs/engineering/DECISIONS.md`.
2. Sigue la política de recursos en `docs/engineering/RESOURCE_POLICY.md` antes de iniciar cargas de trabajo.
3. Usa el checkpoint y la tarjeta de fase activa para continuar con la tarea pendiente más pequeña; conserva la evidencia existente.
4. Mantén actualizados `CHECKPOINT.md`, `DECISIONS.md` y `EVIDENCE.md` con resultados reales y limitaciones.

## Especificación

`docs/spec/punto-de-venta-especificacion-maestra.md` es la fuente canónica. `docs/spec/INDEX.md` enumera las secciones generadas. No edites manualmente los extractos: ejecuta `python3 tools/split-spec.py` después de un cambio autorizado al documento maestro y `python3 tools/split-spec.py --check` para verificar consistencia.

El servidor demo y sus pruebas no constituyen una validación de seguridad, persistencia, cifrado, TLS ni compatibilidad de plataformas. Consulta las fases y decisiones antes de declarar cualquier requisito cualificado.
