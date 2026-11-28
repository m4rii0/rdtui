# Propuesta de refactor de rdtui

Registro de decisiones propuesto sobre `ac93690`. Las referencias apuntan al código anterior al refactor. Los criterios de aceptación distinguen las garantías que ya hay que conservar de los casos nuevos que conviene cubrir.

**Orden para empezar:** proteger la entrada del token (§10), fijar la identidad del torrent en acciones diferidas (§13), y llevar la autorización de sobrescritura hasta el archivo (§1–2). Son cambios independientes que protegen credenciales, borrados y archivos existentes. La numeración agrupa el resto por área, no por gravedad.

**Decisiones de compatibilidad al aplicar el refactor:** se mantiene la prioridad del token de entorno, seguida del token guardado y de las credenciales de dispositivo. Iniciar sesión con un dispositivo no borra las preferencias. Los endpoints personalizados HTTP(S) siguen soportados; una URL base no válida se rechaza al arrancar. Los escritores de configuración se serializan por instancia. Para cambios interactivos simultáneos de la misma sesión prevalece la primera sustitución que consigue confirmarse. Los contratos vigentes se recogen en [`architecture.md`](architecture.md).

## Descargas y lotes

### 1. Hacer efectiva la decisión de sobrescritura en el destino final

- `internal/app/download_target.go:20-36` resuelve e inspecciona la ruta. `internal/app/bulk_queue.go:217-239` obtiene la decisión del usuario, pero al iniciar entrega URL y nombre. `pkg/models/models.go:95-99` no distingue «crear solo si no existe» de «sustituir el archivo confirmado».
- `internal/directdl/manager.go:157-164` abre el destino con `os.Create` antes de acabar la transferencia. Un archivo que apareció después de la inspección puede truncarse, y un fallo a mitad de una sustitución puede destruir la copia anterior. En `internal/aria2/manager.go:606-614` se pide `Continue` independientemente de la decisión.
- **Cambio:** pasar el destino preparado y la política de escritura hasta el backend en las descargas individuales y en cola. Descargar a un archivo temporal en el mismo directorio y publicar solo tras completarlo, con una operación que respete la política si el destino ya existe. Mantener separadas la reanudación y la autorización para sustituir.
- **Aceptación:** si aparece un archivo tras la inspección, el inicio sin permiso de sustitución conserva sus bytes. Si se autoriza sustituir y falla la descarga, sigue disponible la copia previa. Probar ambos backends y la ruta mostrada al usuario.

### 2. Dar un significado verificable a «descarga completada»

- `internal/directdl/manager.go:138-170,200-212` hace un GET sin rango, acepta cualquier `2xx` y declara éxito al alcanzar EOF y cerrar el archivo. Así, un `206` con una parte del objeto o un `204` pueden acabar como transferencia completa. El resultado también determina qué torrents se preseleccionan para borrar (`README.md:319`).
- **Cambio:** validar que la respuesta corresponde al objeto completo antes de publicar el archivo y marcar el elemento como correcto. No exigir `Content-Length` cuando el protocolo no lo proporciona.
- **Aceptación:** un `206` parcial y un `204` no publican el destino ni habilitan su limpieza. Un `200` vacío válido y un `200` enviado por fragmentos sin longitud declarada sí pueden completarse.

### 3. Separar la admisión en aria2 de la primera consulta de progreso

- `internal/aria2/manager.go:169-203` ya tiene un GID confirmado y un estado inicial válido, pero espera a `DownloadStatus` antes de devolverlos. Mientras tanto, `internal/app/downloads.go:175-198` no puede publicar la descarga admitida.
- **Cambio:** devolver el GID y el estado de espera en cuanto `AddURI` lo confirme. El observador que ya existe se ocupa del progreso. Mantener el tratamiento especial de un inicio incierto **sin** GID.
- **Aceptación:** con `TellStatus` bloqueado, el llamador ya recibe el GID y `Current` identifica la descarga. Otro inicio no crea una segunda transferencia. Al desbloquearse la consulta, el progreso se asocia a la referencia original.

### 4. Un único responsable del apagado de aria2; una espera por llamador

- `internal/aria2/manager.go:331-398` encarga la limpieza a un trabajador, pero al vencer el contexto también llama a `interrupt()` de forma síncrona. Tanto la parada del proceso como el cierre del cliente RPC pueden bloquear (`internal/aria2/manager.go:761-777,805-810`).
- **Cambio:** cerrar la admisión e iniciar una única interrupción y espera de los recursos. Cada `Shutdown(ctx)` observa la misma finalización hasta su propio plazo.
- **Aceptación:** bloquear `Kill` o `Close` en el doble de prueba, no solo `AddURI`. El primer llamador cuyo plazo vence debe volver aunque la limpieza siga bloqueada; los nuevos inicios deben rechazarse; otro llamador debe poder esperar a que la limpieza termine.

### 5. Clasificar los fallos por el trabajo que todavía se puede ejecutar

- **Cola:** aria2 conserva `ErrBackendLost` si murió su proceso (`internal/aria2/manager.go:413-416,515-527`). `internal/app/bulk_queue.go:248-290` puede avanzar como si solo hubiese fallado un archivo. Ante la pérdida permanente, conservar la causa en el elemento afectado y contabilizar los restantes como no iniciados, sin resolver más enlaces, preguntar por archivos ni iniciar transferencias.
- **Lote:** `internal/app/batch.go:125-139` interpreta un error de elemento que coincida con `context.DeadlineExceeded` o `context.Canceled` como interrupción del lote. El cliente HTTP tiene su propio plazo (`cmd/rdtui/main.go:120`). Basar la interrupción del lote en su contexto propietario; conservar el error y, en una mutación ambigua, la incertidumbre del elemento.
- **Aceptación:** el fallo permanente del backend detiene la cola; un fallo ordinario de archivo no la detiene. Si vence solo una petición, se registra su resultado sin repetir la mutación y se intenta el elemento siguiente. Si se cancela el lote, no se emiten nuevas peticiones.

## Composición, demo y distribución

### 6. Un solo `Runtime` por sesión interactiva

- `cmd/rdtui/main.go:41-54,73-96` crea un `Runtime` de proceso. Demo lo reutiliza; producción pasa su contexto a `NewApplication`, que crea otro en `internal/app/compose.go:52`. La TUI recibe el interior y el cierre coordina ambos. Los comandos de actualización son síncronos.
- **Cambio:** conservar el contexto de señales en el CLI y dar a cada sesión interactiva un único `Runtime` para admisión, cancelación y espera. Los comandos síncronos pueden usar directamente el contexto de señales.
- **Aceptación:** salir o recibir una señal impide admitir trabajo nuevo y espera al que ya se admitió, con el mismo plazo compartido de dos segundos. Demo y producción deben cumplir el mismo contrato. Esto no fusiona el contexto de una consulta con el de una transferencia.

### 7. Almacenar cada torrent de demo una sola vez

- `internal/demo/service.go:31-34,415-436` conserva `Torrent` por separado y embebido en `TorrentInfo`. `SelectFiles` actualiza estado y progreso dos veces (`:161-179`) y `seedData` sincroniza manualmente las fechas (`:387-395`).
- **Cambio:** almacenar el detalle y obtener de él el resumen para la lista. Al devolver datos con slices mutables, mantener la propiedad de los datos dentro del servicio.
- **Aceptación:** seleccionar archivos y volver a listar muestra el mismo estado y progreso que abrir el detalle; una observación anterior no permite modificar el estado del servicio.

### 8. Usar los mismos destinos de publicación para compilar y actualizar

- `Makefile:39-47` y `internal/update/asset.go:27-44` enumeran por separado los seis pares de plataforma/arquitectura y los nombres de los binarios. Ambas listas pueden ser internamente correctas y discrepar entre sí.
- **Cambio:** una tabla de destinos consumida por `build-all` y el actualizador. Mantener los nombres públicos existentes, el sufijo `.exe` y el rechazo de plataformas no soportadas.
- **Aceptación:** para cada destino, el nombre que selecciona el actualizador aparece entre los archivos que publicaría el proceso de release. Una plataforma nueva necesita una sola entrada.

### 9. Probar la publicación sin depender de los rótulos de GitHub Actions

- `scripts/release_test.go:158-200` interpreta sangrías y nombres de pasos del YAML para extraer shell. `:250-265` compara todos los argumentos de `gh` en orden exacto, aunque varios flags sean independientes. Cambiar un rótulo o reordenar esos flags puede romper pruebas sin cambiar el release.
- **Cambio:** extraer los comandos de preparación y publicación a scripts usados por Actions y por las pruebas. Comprobar versión, archivos, canal, tratamiento de releases existentes y opciones relevantes. Mantener una comprobación de la **secuencia real** de verificación, checksums y tag, que sí determina si se publica un release incompleto (`.github/workflows/release.yml:92-129`).
- **Aceptación:** renombrar un paso no rompe la suite. Publicar una RC como `latest`, omitir `checksums.txt` o enviar el tag tras fallar una verificación sí la rompe.

## Autenticación e integraciones

### 10. Tratar la entrada del token como dato sensible desde la primera tecla

- `internal/tui/model.go:424-451` registra `msg.String()` antes de comprobar el modo; el campo de token usa la misma entrada que una URL, sin activar el enmascarado. `internal/debug/debug.go:23-39` abre el log con modo `0644` y contempla el directorio temporal. Con depuración activa se puede reconstruir un token tecleado.
- **Cambio:** definir explícitamente cuándo una entrada es secreta tanto para renderizado como para diagnóstico. Registrar acciones o modos en lugar de caracteres. Usar almacenamiento privado para el log. Ejecutar el helper privado de Windows antes de `debug.Init`: el subproceso hereda el entorno (`internal/download/windows_launcher.go:18-30`) y hoy puede truncar el log del padre (`cmd/rdtui/main.go:28-35`).
- **Aceptación:** escribir o pegar un token ficticio, fallar al enviarlo y cancelar. Ni la vista ni las pulsaciones registradas revelan el token. Al abrir después un campo de URL, se vuelve a ver el texto. Invocar el helper conserva las entradas de diagnóstico previas.

### 11. Validar las credenciales recibidas antes de sustituir las guardadas

- `internal/realdebrid/client.go:333-375` decodifica respuestas OAuth sin validar todos los campos necesarios. En `internal/auth/session.go:213-233` un refresh puede pasar a persistencia antes de comprobar si sirve para autenticarse. Un `200` con `{}` no equivale a unas credenciales nuevas.
- **Cambio:** en la frontera HTTP, distinguir respuesta inválida, rechazo de credenciales y rotación válida. Conservar el mecanismo que guarda en memoria una rotación válida cuando falla el disco. Definir también qué intento interactivo puede confirmar una sustitución si terminan dos fuera de orden (`internal/auth/auth.go:46-114`); devolver una vista sin secretos de la sesión que se confirmó, sin una segunda lectura independiente (`internal/app/service.go:20-42`).
- **Aceptación:** una respuesta inválida no cambia `auth.json`; un fallo de disco tras rotación válida permite reintentar sin otro intercambio. Con dos intentos de login vivos y finalización invertida, sesión activa, persistencia y resultados deben respetar la misma regla de precedencia.

### 12. Separar las reglas HTTP del proveedor de las de una fuente anónima

- La configuración de producción permite redirecciones por defecto (`cmd/rdtui/main.go:120`). `internal/realdebrid/client.go:424-435` atribuye el estado HTTP final al bearer de la petición inicial. Definir qué redirecciones se admiten para API/OAuth y para obtener un `.torrent` anónimo, antes de atribuir un `401` o repetir un cuerpo de mutación. Probar dos orígenes locales y observar qué peticiones recibe cada uno.
- `internal/realdebrid/client.go:226-261,461-467` carga en memoria archivos de torrent y cuerpos de error completos. Dar límites propios a ambos, identificar el origen del fallo y conservar la comprobación de autenticación antes de acceder a la fuente y la consulta del token vigente antes de subirla.
- `internal/realdebrid/client.go:315-331` clasifica como pendiente texto que contiene `pending` o `denied`. La TUI decide volver a consultar a partir de ese resultado (`internal/tui/auth_model.go:99-115`). Documentar con respuestas representativas del proveedor qué significa «seguir esperando»; probar también denegación terminal, expiración, limitación de frecuencia y cuerpo no JSON. No cambiar el comportamiento de compatibilidad basándose únicamente en el nombre de un estado.

## TUI: identidad y navegación

### 13. Capturar el torrent al abrir el flujo y asociar el borrado a la transferencia admitida

- `internal/tui/model.go:88-98,1102-1120` conserva las opciones de los selectores, pero al confirmar vuelve a leer `m.detail.ID`. Un refresco que termine con el selector abierto puede cambiar el detalle o dejarlo vacío (`internal/tui/torrents_model.go:66-108`). Guardar el ID junto a las opciones al abrir el selector. Si el origen desaparece, invalidar la acción explícitamente; no redirigirla al siguiente torrent.
- `internal/tui/model.go:1240-1248` asigna el origen de la descarga **antes** de saber qué transferencia admite el coordinador. Si ya se descargaba A al pedir B, el coordinador puede devolver A (`internal/app/downloads.go:145-150`). La TUI cambia el mensaje de estado al reutilizarla, pero el borrado posterior usa el ID que guardó para B (`internal/tui/downloads_model.go:124-148`; `internal/tui/model.go:1029-1036,1194-1206`).
- **Cambio y aceptación:** vincular `DownloadRef` con el torrent solo al admitir una transferencia nueva. Al reutilizarla, conservar su asociación original o deshabilitar el borrado si se desconoce el origen. Recorrer A activa → solicitar B → termina A → confirmar borrado y comprobar **qué ID recibió el servicio**. En los selectores, intercalar un refresco vacío y otro que seleccione B: confirmar nunca debe fallar por un puntero nulo ni enviar a B los archivos de A.

### 14. Un único diálogo debe ser dueño de la siguiente pulsación

- `internal/tui/bulk_download.go:136-148,192-205` preserva los diálogos de salida y ordenación ante mensajes de cola. El flujo individual protege la salida, pero puede sustituir el diálogo de ordenación por la pregunta de sobrescritura (`internal/tui/downloads_model.go:46-57,150-164`). Ambos aceptan Enter (`internal/tui/shortcuts_popup.go:5-10,72-76`).
- **Cambio:** tanto la cola como la descarga individual publican la decisión pendiente. Navegación decide cuándo mostrarla y conserva el propietario de la entrada hasta que el usuario cierra el diálogo actual. Mantener las comprobaciones de identidad de cola y elemento.
- **Aceptación:** pedir una descarga individual, abrir ordenación y entregar después el resultado «archivo existente». Enter aplica el orden; solo una pulsación posterior, con la confirmación visible, puede autorizar la sustitución. Repetir con cola y con el diálogo de salida.

### 15. Reanudar la observación de trabajo activo tras recuperar la sesión

- `internal/tui/model.go:283-299` invalida las consultas de estado de cola y descarga cuando hace falta autenticación. Las tres rutas de éxito en `internal/tui/auth_model.go:45-97` refrescan solo la lista. `internal/tui/auth_composition_test.go:140-151` pide el refresco manualmente.
- **Cambio y aceptación:** una transición de «sesión disponible» refresca la lista y vuelve a observar la cola o transferencia retenida. Entregar una finalización después de volver a entrar: se debe ver sin pulsar refrescar y sin repetir una descarga, mutación o decisión de sobrescritura.

### 16. Compartir la lectura del navegador y descartar respuestas obsoletas

- `internal/tui/browser.go:79-128,357-408` lista y autocompleta con reglas distintas para enlaces simbólicos a directorios. El autocompletado lee el disco durante el manejo de la tecla (`internal/tui/model.go:530-538`). Una lectura asíncrona se acepta por ruta aunque haya cambiado la opción de archivos ocultos (`internal/tui/browser.go:66-72,140-151`).
- **Cambio y aceptación:** una lectura asíncrona y una sola clasificación de entradas por directorio consultado; usar los resultados para listar y completar por prefijo. Identificar cada petición también cuando se relee la misma ruta. El enlace a un directorio debe aparecer en ambas vistas. Si dos respuestas llegan en orden inverso, prevalece la opción de ocultos más reciente. `..` sigue siendo una acción propia de la lista.

## Pruebas, comentarios y código sobrante

| Lugar | Decisión propuesta |
|---|---|
| `internal/tui/view.go:375-394`, `internal/tui/torrent_table.go:266-276` | Migrar las pruebas de tres helpers de pie de pantalla y de `filterTorrents` a la vista y búsqueda reales; después retirar los cuatro helpers, cuyos únicos llamadores son pruebas. Hay una discrepancia observable: al buscar, el pie anuncia `? help` pero `?` se inserta en la consulta (`internal/tui/activity.go:104-124`, `internal/tui/search_test.go:454-469`). Derivar la pista de la acción activa. |
| `internal/tui/async_test.go:467-517`, `internal/tui/torrents_model_test.go:1033-1048` | Tres nombres de fallo entregan la misma instantánea y otra prueba adelanta el índice en el propio fixture. Mantener en TUI las diferencias visibles; verificar la continuación real observando el siguiente inicio en el backend (`internal/app/bulk_queue_test.go:517`, `internal/tui/bulk_queue_test.go:304-318`). |
| `internal/tui/bulk_queue_test.go:48-73` | El doble de cola comparte el slice de elementos con el estado anterior; producción devuelve copias (`internal/app/bulk_queue.go:107-123`). Entregar observaciones independientes: modificar el siguiente resultado del doble no debe cambiar la pantalla antes de `Update`. |
| `internal/tui/view_test.go:141-147`, `internal/tui/ux_integration_test.go:33-40` | Exigir una flecha en la columna esperada y comprobar qué diálogo se abrió antes de cerrarlo. Hoy pueden pasar si no aparece la flecha o si se ignora la navegación de ida y vuelta. |
| `internal/config/repository_test.go:104-155` | Sustituir la comprobación del mutex concreto por una prueba con dos operaciones coordinadas y un almacén controlado. Ambas modificaciones deben sobrevivir y no debe publicarse una escritura fallida. |
| `internal/tui/model.go:811-845`, `internal/tui/shortcuts_popup.go:42-52,97-111`, `internal/tui/popup.go:365-377`, `internal/tui/view.go:527-539` | Definir una vez las teclas y operaciones comunes de selección y el cálculo de la ventana visible. Mantener las reglas de confirmación y los tipos de ID específicos de cada flujo. |
| `internal/tui/auth_model.go:37-39`, `internal/tui/async_test.go:413-419`, `internal/tui/styles.go:94,102,125,130` | Retirar los comentarios que contradicen el flujo o repiten declaraciones. La prueba que dice ejecutar un comando construye el mensaje a mano: corregir la prueba si la intención era cubrir ese recorrido. Conservar la razón para consultar la sesión autorizada en lugar de la copia de la TUI (`internal/tui/model.go:413-418`) y la limitación externa de GitHub sobre releases pendientes (`.github/workflows/release.yml:20-21`). |
| `internal/realdebrid/client.go:83-85` | Retirar `SetToken`, sin llamadores, para evitar una segunda vía mutable junto a la fuente de token consultada por petición. |
| `internal/tui/flash.go:18-40`, `internal/tui/model.go:323-325` | El temporizador de un aviso borra el aviso que esté en pantalla cuando vence, aunque ya sea otro. Asociar su expiración con el aviso que la programó. Mostrar A, mostrar B y entregar el vencimiento de A: B debe permanecer hasta su propio vencimiento. |

## Contratos que requieren una decisión explícita

- **Backend de escritorio:** el puerto de portapapeles pierde la cancelación de una operación y reduce distintos errores a un booleano (`internal/app/batch.go:203-222`, `internal/download/handoff.go:17-26,49-62`). Propagar el contexto del lote además del cierre de aplicación, conservar el límite total de cinco segundos y distinguir un helper ausente de uno que falló. Con un helper bloqueado, cancelar el lote no debe lanzar el siguiente candidato.
- **Configuración de autenticación:** al arrancar prevalece el token privado configurado; iniciar sesión con un dispositivo no elimina ese token (`internal/auth/auth.go:14-26,103-114`). Decidir qué debe ocurrir tras reiniciar y explicarlo, distinguiendo preferencia persistida de variable de entorno. Los endpoints llamados «test overrides» también se usan en producción (`internal/config/config.go:15-25`, `internal/config/repository.go:42-49`): aclarar si son una opción soportada antes de modificar su validación o la compatibilidad del JSON.
- **Persistencia y plataformas:** el repositorio serializa cambios dentro de una instancia y guarda mediante sustitución atómica; no ofrece fusión entre procesos (`docs/architecture.md:248-255`). Mantener ese límite salvo que haya un requisito de concurrencia entre instancias. La documentación describe CI nativa para persistencia (`docs/architecture.md:299-304`), pero `.github/workflows/verify.yml:17-41` solo ejecuta Ubuntu. Añadir verificaciones nativas acotadas de configuración e integración de escritorio, o corregir la garantía documentada.
- **Fechas del proveedor:** `internal/realdebrid/client.go:470-482` interpreta solo los primeros 19 caracteres; hay una prueba que espera hora local incluso con `Z` (`internal/realdebrid/client_test.go:48-71`). Establecer el contrato con ejemplos de offsets, fracciones y sufijos no válidos antes de modificar esa compatibilidad.

## Línea base

En Linux, con Go 1.27.4, pasaron `go test ./...`, `go test -race ./...` y las nueve pruebas de `python3 -B -m unittest discover -s scripts/tests`. Es la línea base del código existente, no evidencia de que los escenarios de aceptación nuevos ya estén cubiertos. No se probaron servicios en vivo ni ejecución nativa en Windows/macOS.

## Cómo verificar el refactor

```sh
make verify
make test-race
make build-all
python3 -B -m unittest discover -s scripts/tests
```

`TestBackendPublishesOnlyAuthorizedBytes` usa un servidor HTTP local y ejecuta el mismo contrato con el backend directo y, si está instalado, el binario `aria2c`. Comprueba tanto la aparición tardía de un archivo como la publicación de una sustitución sin consultar el progreso desde la TUI. Las pruebas de release usan un remoto Git temporal; no hacen una publicación en GitHub. La CI nativa de Windows y macOS complementa la compilación cruzada.
