# CrossBits: plan

Servicio propio que detecta cuando se publica algo (un post de Ghost, una entrada RSS, un webhook) y lo publica en Telegram, LinkedIn y otras redes. Un binario en Go, una base SQLite y una imagen de Docker.

Estado: **fase 1 construida y probada en @gymder**, panel de la fase 2 construido, Bluesky, Mastodon y Discord adelantados de la fase 4, y las fuentes RSS y webhook y el destino webhook adelantados de la fase 3. Threads y Facebook, de la fase 5, construidos, y también Slack y Teams. Falta ver salir solo un post nuevo, probar Bluesky, Mastodon, Threads, Facebook, Slack y Teams con cuentas reales, y LinkedIn. Plan escrito el 25 de diciembre de 2026.

## 1. Resumen

| Tema | Decisión |
|---|---|
| Nombre | CrossBits, de *cross-posting* |
| Lenguaje | Go, un solo binario |
| Datos | SQLite en un volumen |
| Imagen | `scratch`, usuario sin privilegios, sistema de archivos de solo lectura |
| Panel | Solo en `127.0.0.1`, se entra por túnel SSH y con un enlace de un solo uso |
| Credenciales | Cifradas con AES-256-GCM. La clave maestra va en un archivo aparte |
| Ghost | Consulta periódica como fuente fiable. El webhook es opcional |
| X | Descartado. Su API es de pago y no se va a usar Buffer |
| Primer uso real | Tecnonucleous a Telegram, después la página de empresa en LinkedIn |

**Dificultad:** media-baja. El núcleo y Telegram son sencillos. Lo que da más trabajo es no publicar dos veces si algo falla a medias, y los permisos de LinkedIn.

## 2. ¿Merece la pena hacerlo?

| Opción | A favor | En contra |
|---|---|---|
| [n8n](https://n8n.io) | Hace esto y mucho más, sin programar | Muy grande para esta tarea. Más superficie que proteger y actualizar |
| [Postiz](https://github.com/gitroomhq/postiz-app) | 44.500 estrellas, muchas redes | Es un planificador para escribir posts. Usa Temporal y su guía parte de 2 GB de RAM. AGPL |
| [OpenPost](https://github.com/getopenpost/openpost) | Un contenedor, muchas redes, lee RSS | Necesita PostgreSQL. El RSS crea borradores, no publica solo. AGPL |
| [Mixpost](https://github.com/inovector/mixpost) | Maduro, 4.000 estrellas | La edición libre no anuncia LinkedIn ni Telegram |
| [Pregona](https://github.com/spaulah/pregona) | Lo más parecido: pequeño, en Rust, de RSS a redes | Sin LinkedIn ni panel. Nació este mes y tiene 1 estrella |
| Zapier o IFTTT | Nada que mantener | De pago, y las credenciales las guarda otro |

**Decisión:** hacerlo. No he encontrado nada pequeño que publique solo, tenga Telegram y LinkedIn, y no necesite otra base de datos.

**Cuándo no merecería la pena:** si acabo queriendo un calendario, un editor de imágenes o flujos con ramas. Para eso, OpenPost o n8n ya existen.

## 3. Lo que he comprobado y cambia el diseño

### Ghost no reintenta los webhooks

**Dato:** en el [código de Ghost](https://github.com/TryGhost/Ghost/blob/main/ghost/core/server/services/webhooks/webhook-trigger.js), cada webhook se envía una vez, con 2 segundos de espera. Si CrossBits está reiniciando en ese momento, el aviso se pierde. Con una respuesta `410`, Ghost borra el webhook. Además, por defecto no llama a direcciones internas, así que no serviría apuntarlo a otro contenedor.

**Decisión:** la fuente fiable es la Content API de Ghost, consultada cada 2 minutos. El webhook, si se activa, solo dice «mira ahora». Así no se pierde nada y la primera versión no necesita ningún puerto abierto.

**Comprobado otra vez el 25-12-2026** con el código de Ghost 6.84.0 y el de `main`, que son iguales en esto. Tres datos más:

- Los webhooks tampoco se envían durante una importación.
- Con una clave errónea, Ghost deja unos 100 intentos y después bloquea al menos una hora. Por eso CrossBits solo insiste una vez por hora si la clave falla.
- Cloudflare deja pasar las consultas de un servicio a la Content API de tecnonucleous.com.

La firma del webhook es `X-Ghost-Signature: sha256=<hex>, t=<ms>`, y es el HMAC-SHA256 del cuerpo seguido de la marca de tiempo.

### X queda fuera

**Dato:** la API gratuita se cerró a cuentas nuevas en febrero de 2026, [según varias guías](https://postproxy.dev/blog/x-api-pricing-2026/). La [tarifa oficial](https://docs.x.com/x-api/getting-started/pricing) es de **0,20 $ por post con enlace**.

**Decisión (25-12-2026):** no se publica en X. También he descartado:

- **Buffer:** su plan gratis lo permite, pero no se va a usar. Guardaría los permisos y añade un intermediario.
- **Public Utility App:** gratis, pero X la [reserva](https://devcommunity.x.com/t/question-about-for-good-public-utility-apps-eligibility-application-process-free-scaled-access/260640) a servicios públicos con avisos críticos.
- **Automatizar la web o usar cookies:** va contra sus normas y pueden suspender la cuenta.

Si algún día cambia, X sería un destino más y no obliga a tocar el resto.

### LinkedIn caduca cada 60 días

**Dato:** publicar en el **perfil personal** es de autoservicio, con el permiso [`w_member_social`](https://learn.microsoft.com/en-us/linkedin/consumer/integrations/self-serve/share-on-linkedin). El token dura 60 días y la [renovación automática](https://learn.microsoft.com/en-us/linkedin/shared/authentication/programmatic-refresh-tokens) es solo para socios aprobados.

**Dato:** publicar en una **página de empresa** exige la Community Management API. LinkedIn la da [solo a organizaciones legales registradas](https://learn.microsoft.com/en-us/linkedin/marketing/community-management-app-review), con revisión previa y correo de empresa. No sé si aceptan a un autónomo.

**Decisión (25-12-2026):** publicar en la página de empresa. Hay que pedir antes la aprobación de LinkedIn, y puede que no la den. El perfil personal queda como alternativa si la rechazan. CrossBits avisa por Telegram 7 días antes de caducar el token, y reconectar es entrar en el panel y pulsar un botón.

**Mantenimiento:** LinkedIn saca una versión de la API al mes y [mantiene cada una un año como mínimo](https://learn.microsoft.com/en-us/linkedin/marketing/versioning). Hay que subirla al menos una vez al año. Tampoco lee la vista previa del enlace: hay que enviar título, descripción e imagen.

## 4. Stack

He montado el mismo servicio mínimo (HTTP, SQLite y una página) en Go y en Node, y lo he medido en Docker:

| | Go 1.27 | Node 26 |
|---|---|---|
| Memoria en reposo | 3,4 MB | 18,7 MB |
| Memoria tras 3.000 peticiones | 11,8 MB | 33,3 MB |
| Tamaño de la imagen | 17,8 MB | 259 MB |

Es una prueba mínima. La aplicación completa gastará más, y el objetivo es quedarse **por debajo de 40 MB**. Como referencia, ReplyBits (Node) usa 42 MB en el servidor y Ghost 710 MB.

**Decisión: Go.** Además del consumo:

- **Seguridad:** la imagen lleva solo el binario, sin shell ni gestor de paquetes.
- **Pocas dependencias:** servidor web, plantillas, cifrado, JSON y XML vienen de serie. Solo hace falta una externa, `modernc.org/sqlite`. El OAuth de LinkedIn son dos peticiones y no necesita librería.
- **Mantenimiento:** Go promete compatibilidad entre versiones 1.x, así que actualizar suele ser recompilar.

**Alternativas:** Node sería lo más rápido de empezar, porque ReplyBits ya tiene cola, panel y cifrado, pero pesa más. Rust gastaría parecido a Go y cuesta más de mantener. Python y PHP gastan más y la imagen es mayor.

**Panel:** HTML generado en el servidor con `html/template` y muy poco JavaScript, sin React ni paso de compilación.

## 5. Cómo funciona

Una **receta** une una fuente con uno o varios destinos:

```
Fuente  →  Filtro  →  Espera  →  Plantilla por red  →  Destinos
Ghost      etiquetas   10 min     texto y límite        Telegram
RSS        autor                  de cada red           LinkedIn
Webhook                                                 Webhook
```

Es la parte útil de Zapier para esto: un disparador y varias acciones. **Sin ramas, sin bucles y sin código del usuario.** Quien necesite más puede usar el destino «webhook» hacia n8n.

1. La fuente encuentra algo nuevo y lo guarda en `items`, con un identificador único.
2. Por cada destino se crea una entrega en `deliveries`. La base impide que haya dos para el mismo post y destino.
3. La cola espera el margen, prepara el texto y publica.
4. Se guarda el enlace del post publicado, o el error.

### No publicar dos veces

Si la red responde con un error claro, se reintenta con esperas cada vez más largas. Si la conexión se corta **después** de enviar, no se sabe si se publicó. En ese caso la entrega queda en «dudosa», no se reintenta sola y avisa. Prefiero un post de menos que uno repetido.

### Estructura del código

```
cmd/crossbits/      arranque y comandos (serve, login, backup, key rotate, test)
internal/source/    ghost, rss, webhook
internal/target/    telegram, linkedin, webhook… un archivo por destino
internal/recipe/    filtros y plantillas
internal/queue/     entregas, reintentos y límites
internal/store/     SQLite y migraciones
internal/vault/     cifrado de credenciales
internal/safehttp/  cliente HTTP único para todas las salidas
internal/service/   acciones comunes de los comandos y el panel
internal/panel/     páginas del panel
internal/text/      textos en inglés y español
```

Añadir una red es escribir un archivo que cumpla esta interfaz, con sus pruebas:

```go
type Target interface {
	Limits() Limits
	Render(item Item, tpl Template) (Post, error)
	Publish(ctx context.Context, cred Credential, post Post) (Result, error)
}
```

## 6. Acceso al panel

| Opción | Valoración |
|---|---|
| **Túnel SSH** | Nada expuesto a internet. Usa las claves SSH que ya tengo. **Elegida** |
| Público con contraseña y segundo paso | Cómodo desde el móvil, pero hay que defender un formulario de acceso para siempre |
| Interfaz dentro de SSH | Llamativa, pero abre otro servidor SSH y es peor para previsualizar posts |
| VPN (Tailscale, WireGuard) | Buena opción y compatible con esta. No quiero que sea obligatoria |
| Cloudflare Access | Sirve, pero ata el proyecto a Cloudflare |

**Sí, por SSH es lo mejor aquí.** Es un panel que usa una persona de vez en cuando. En el servidor el puerto se publica solo en `127.0.0.1`, y se entra así:

```bash
ssh -N -L 8790:127.0.0.1:8790 usuario@servidor
```

```bash
ssh usuario@servidor docker exec crossbits crossbits login
```

El segundo comando da un enlace que vale una vez y caduca a los 5 minutos. **No hay contraseña que guardar ni que robar.** El túnel solo no basta, porque otro programa del servidor también podría llegar a ese puerto.

**Desde el móvil:** las aprobaciones y los avisos van por un bot privado de Telegram, que solo obedece a mi ID numérico y no necesita puertos abiertos.

**Conectar destinos:** Telegram solo pide pegar el token del bot. LinkedIn usa OAuth y su documentación pide una dirección de vuelta con HTTPS, que el panel no tiene. Para eso, el panel permite pegar a mano la dirección a la que vuelve el navegador. Hay que probarlo en la fase 0.

## 7. Seguridad

| Riesgo | Protección |
|---|---|
| Alguien envía webhooks falsos | Secreto obligatorio. Quien sabe firmar usa Standard Webhooks, con 5 minutos como máximo. Quien no sabe, el secreto en `Authorization`. Un mensaje repetido no publica otra vez |
| Roban el secreto del webhook de Ghost | El webhook no trae contenido. El texto siempre se lee del blog configurado, así que no se puede publicar otra cosa |
| Una importación o un cambio masivo dispara cientos de posts | Solo se publica lo de las últimas 48 horas. Al crear una receta, lo anterior se da por visto |
| Un fallo o un ataque genera una ráfaga | Límite por destino y día. Con más de 3 publicaciones en una hora, la receta se pausa y avisa |
| Entran en Ghost y publican spam | Margen de 10 minutos con botón de cancelar, o aprobación manual. **No lo evita del todo** |
| Enlaces a otros sitios | El enlace tiene que ser del dominio de la fuente |
| Roban la base o una copia | Credenciales cifradas. La clave no está ni en la base ni en la copia |
| Una URL maliciosa apunta a la red interna | Todas las salidas pasan por `safehttp`, que bloquea direcciones privadas, limita el tamaño y no sigue redirecciones raras |
| Tokens en los registros | Tipo `Secret` que siempre se imprime como `***`, con una prueba que lo comprueba |
| Una dependencia comprometida | Una sola dependencia externa, versiones fijadas, `govulncheck` en cada cambio e imagen firmada |

### Cifrado de credenciales

- AES-256-GCM, de la librería estándar. Cada valor va ligado a su conexión, así que no se puede copiar de una fila a otra.
- La clave maestra se monta como archivo (`/run/secrets/crossbits_key`). No va en una variable de entorno, porque se vería con `docker inspect`. Copia en 1Password.
- `crossbits key rotate` cambia la clave y vuelve a cifrar todo.
- El panel nunca enseña una credencial guardada, solo sus 4 últimos caracteres.

**Límite real:** protege si se filtra la base o una copia. Quien tenga `root` en el servidor puede leer la clave. Evitarlo exigiría escribir una contraseña en cada reinicio, y no compensa.

### Permisos mínimos

- **LinkedIn:** solo el permiso de publicar en la página y lo justo para identificarla.
- **Telegram:** un bot distinto del de avisos, administrador del canal solo con permiso de publicar.
- **Ghost:** solo la clave de la Content API, que es de lectura y de contenido ya público.

### Contenedor

```yaml
services:
  crossbits:
    container_name: crossbits
    image: pepebits/crossbits:1.0.0
    read_only: true
    user: "65532:65532"
    cap_drop: [ALL]
    security_opt: ["no-new-privileges:true"]
    mem_limit: 96m
    pids_limit: 64
    ports: ["127.0.0.1:8790:8790", "127.0.0.1:8791:8791"]
    volumes: ["crossbits_data:/data"]
    secrets: [crossbits_key]
```

Red propia de Docker, sin compartirla con otros contenedores. Los webhooks entrantes van en **otro puerto**, el 8791, apagado por defecto, para que el panel nunca se publique por error.

## 8. Destinos

| Destino | Acceso | Límite | Coste | Fase |
|---|---|---|---|---|
| Telegram | Bot administrador del canal | 4.096 caracteres, 1.024 con foto | Gratis | 1 |
| LinkedIn, página de empresa | Community Management API, con aprobación | Por verificar | Gratis | 2 |
| Webhook firmado | Secreto propio | 10.000 caracteres | Gratis | Hecho, sin probar con un servicio real |
| Bluesky | Contraseña de aplicación | 300 caracteres | Gratis | Hecho, sin probar con cuenta real |
| Mastodon | Token con `profile` y `write:statuses` | 500 caracteres | Gratis | Hecho, sin probar con cuenta real |
| Discord | URL de un webhook | 2.000 caracteres | Gratis | Hecho y probado (26-12-2026) |
| LinkedIn, perfil | OAuth 2.0, reconectar cada 60 días | 150 peticiones al día | Gratis | Solo si rechazan la página |
| Threads | Token de una app propia de Meta, sin revisión. Dura 60 días y se renueva solo | 500 caracteres, un emoji cuenta como sus bytes | Gratis | Hecho, sin probar con cuenta real |
| Facebook, página | Token de una app propia de Meta, publicada. El de la página no tiene fecha de caducidad | 5.000 caracteres, puestos por CrossBits | Gratis | Hecho, sin probar con cuenta real |
| Slack | URL de un webhook | 4.000 caracteres | Gratis | Hecho, sin probar con un canal real |
| Teams | URL de un webhook de Workflows | 28 KB, CrossBits pone 5.000 caracteres | Gratis | Hecho, sin probar con un canal real |
| Instagram | App de Meta. Solo admite JPEG | 100 posts al día | Gratis | 5 |

## 9. Fases

Cada fase termina con algo que se puede usar.

**Fase 0. Preparación**
- Decidir los puntos del apartado 11.
- Crear el bot de Telegram y la app de LinkedIn, y comprobar que se puede conectar sin una dirección pública.
- Crear el repositorio.

**Fase 1. Ghost a Telegram, sin panel**
- Núcleo, cola, cifrado, consulta a Ghost, destino Telegram y modo de prueba. Se configura por comandos.
- *Hecho cuando:* un post nuevo sale en un canal de pruebas una sola vez, aunque se reinicie el servicio a mitad, y la memoria queda por debajo de 40 MB.
- *Estado (25-12-2026):* construida y con las pruebas en verde contra servidores falsos. Pico de 13,8 MB. Un post que ya existía salió una sola vez en @gymder, matando el servicio antes y después de publicarlo. Falta ver salir solo un post nuevo.

**Fase 2. Panel y LinkedIn**
- Pedir la aprobación de la página de empresa cuanto antes. El panel no depende de ella y puede salir primero.
- Panel por túnel: conexiones, recetas con vista previa por red, historial, pausa general y aviso cuando LinkedIn vaya a caducar.
- *Hecho cuando:* un post real de Tecnonucleous sale en Telegram y LinkedIn y se puede cancelar en el margen.
- *Estado (25-12-2026):* panel construido, en español e inglés. LinkedIn espera la aprobación de la página de empresa.

**Fase 3. Genérico**
- Hecho (26-12-2026): fuentes RSS y Atom, webhook de entrada y destino webhook firmado.
- Falta: aprobación desde Telegram.
- Hecho (26-12-2026): revisión del panel. Primeros pasos guiados, nombres automáticos, conexiones que se pueden renombrar, errores en su campo y accesibilidad comprobada con axe, teclado, alto contraste y sin JavaScript.
- *Hecho cuando:* otro proyecto, por ejemplo TapBits o los lanzamientos de GitHub, lo usa sin tocar código.

**Fase 4. Versión 1.0 pública**
- Bluesky, Mastodon y Discord (adelantados el 26-12-2026). Documentación e imagen para amd64 y arm64.
- *Hecho cuando:* alguien que no soy yo lo instala siguiendo el README.

**Fase 5. Según haga falta**
- Hecho (26-12-2026): Threads, con renovación automática del token y aviso si falla. LinkedIn puede usar la misma fecha de caducidad y el mismo aviso.
- Hecho (26-12-2026): Facebook, Slack y Teams.
- **Por comprobar en Facebook:** que los posts de una app propia, publicada y sin revisión, los ve todo el mundo. La documentación de Meta no lo deja claro.
- **Mantenimiento:** Facebook usa la versión v27.0 de la API. Meta retira cada versión a los dos años, más o menos.
- Instagram.

### Pruebas

- Servidores falsos de cada destino para probar errores, límites, cortes y claves caducadas sin publicar nada.
- Apagar el servicio en cada paso de la cola y comprobar que no se repite ni se pierde ninguna entrega.
- Una prueba por cada fila de la tabla de riesgos.

## 10. Fuera del alcance

Editor visual de flujos, varios clientes en una instalación, estadísticas, bandeja de respuestas, textos con IA y calendario de publicaciones. Ghost ya programa los posts.

## 11. Decisiones

Tomadas por Daniel el 25-12-2026.

| | Pregunta | Decisión |
|---|---|---|
| 1 | Repositorio | Público con licencia MIT desde el 26-12-2026, antes de la 1.0 |
| 2 | LinkedIn | Página de empresa. Necesita la aprobación de LinkedIn |
| 3 | Publicación | Automática desde el principio, con 10 minutos de margen |
| 4 | Canal de pruebas | @gymder |

**Pendiente:** confirmar el canal real. La recomendación es [@tecnonucleous](https://t.me/tecnonucleous), que tiene 702 suscriptores.

**Nombre:** CrossBits, confirmado el 25-12-2026. Ese día estaba libre en GitHub, Docker Hub, `.app` y `.dev`, y el `.com` cogido. RelayBits también estaba libre, `.com` incluido, pero se confunde con ReplyBits. PostBits, CastBits, EchoBits y FlowBits tienen el `.com` o la cuenta de GitHub ocupados.

## 12. Para seguir en una conversación nueva

> Lee `PLAN.md` entero y el `README.md`. La fase 1, el panel, Bluesky, Mastodon, Threads, Facebook, Discord, Slack, Teams, RSS y los webhooks están construidos. Faltan LinkedIn de la fase 2 y la aprobación desde Telegram de la fase 3. No publiques en ningún canal real sin preguntarme.

## Archivos

| Archivo | Qué es |
|---|---|
| `docs/logo.svg` | Logo para el README, con modo claro y oscuro |
| `docs/banner.png` | Banner del README y de GitHub, 1280 x 640 |
| `docs/brand/` | Icono de producción, pruebas (amarillo) y desarrollo (turquesa) |

El logo es una C cuyo último trozo es el cuadrado rojo de Pepebits, que sale de la letra hacia fuera. El trazo, el hueco y el cuadrado miden lo mismo, 20 unidades, y va en la misma cuadrícula que Pepebits y LoopBits.
