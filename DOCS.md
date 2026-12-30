# ginertia — Technical Reference

> Complete integration reference for **ginertia**, an Inertia.js v3 server adapter for the Gin web framework (Go).
> Written for developers and AI coding agents. Everything here is derived from the library source; where behavior is subtle, the exact rule is stated.

- Module: `github.com/java1001/ginertia`
- Source: https://github.com/java1001/ginertia
- Packages: `ginertia` (core), `ginertia/realtime` (SSE + WebSocket push)
- Requires: Go 1.24+, Gin 1.11+, `github.com/go-playground/validator/v10`
- Client: `@inertiajs/svelte` 3.x (tested 3.8 with Svelte 5, Vite 8); `@inertiajs/vue3` / `@inertiajs/react` 3.x use the same server side
- Docs site: https://ginertia.org

---

## Table of contents

1. [Concepts](#1-concepts)
2. [Project layout](#2-project-layout)
3. [Installation](#3-installation)
4. [Minimal working app](#4-minimal-working-app)
5. [Engine and Config](#5-engine-and-config)
6. [Middleware and request lifecycle](#6-middleware-and-request-lifecycle)
7. [Rendering](#7-rendering)
8. [Props: values, resolvers and prop types](#8-props-values-resolvers-and-prop-types)
9. [Shared props](#9-shared-props)
10. [Redirects](#10-redirects)
11. [Validation errors and flash data](#11-validation-errors-and-flash-data)
12. [History encryption](#12-history-encryption)
13. [Root template and ViewData](#13-root-template-and-viewdata)
14. [Vite integration](#14-vite-integration)
15. [Server-side rendering (SSR)](#15-server-side-rendering-ssr)
16. [CSRF protection](#16-csrf-protection)
17. [Flash stores](#17-flash-stores)
18. [Realtime (SSE, WebSocket)](#18-realtime-sse-websocket)
19. [Wire protocol reference](#19-wire-protocol-reference)
20. [Recipes](#20-recipes)
21. [Testing your handlers](#21-testing-your-handlers)
22. [Production deployment](#22-production-deployment)
23. [Security model](#23-security-model)
24. [Limitations](#24-limitations)
25. [Troubleshooting](#25-troubleshooting)
26. [Complete exported API](#26-complete-exported-api)
27. [Integration checklist](#27-integration-checklist)

---

## 1. Concepts

Inertia lets a server-side framework drive a client-side SPA without a JSON API:

1. A Gin handler calls `ginertia.Render(c, "Users/Index", props)`.
2. **First visit** (normal browser request): the server returns a full HTML document. The page object (component name + props) is embedded as JSON in `<script data-page="app" type="application/json">`. The client boots and mounts the component.
3. **Subsequent visits** (clicking `<Link>`, `router.visit`, form submits): the client sends `X-Inertia: true`. The server returns the page object as JSON. The client swaps components without a full reload.
4. Forms POST/PUT/PATCH/DELETE to normal Gin routes. On validation failure the handler stores errors and redirects back; the client receives the errors as the `errors` prop.

Mapping to Laravel:

| Laravel | ginertia |
|---|---|
| `Inertia::render('Users/Index', [...])` | `ginertia.Render(c, "Users/Index", gin.H{...})` |
| `Inertia::share('key', $v)` | `engine.Share("key", v)` (global) · `ginertia.Share(c, "key", v)` (per request) |
| `fn () => ...` | `func() any`, `func(*gin.Context) (any, error)`, or a typed func such as `func() []User` |
| `Inertia::optional(fn)` | `ginertia.Optional(fn)` (alias `Lazy`) |
| `Inertia::always($v)` | `ginertia.Always(v)` |
| `Inertia::defer(fn, 'group')` | `ginertia.Defer(fn, "group")` · `.Merge()` · `.DeepMerge()` |
| `Inertia::merge($v)` | `ginertia.Merge(v)` · `.Prepend()` · `.MatchOn("id")` · `ginertia.DeepMerge(v)` |
| `Inertia::once(fn)` | `ginertia.Once(fn).Until(time.Hour)` |
| `Inertia::scroll($paginator)` | `ginertia.ScrollPage(items, page, hasMore)` · `ginertia.Scroll(v, ScrollMeta{...})` |
| `back()->withErrors($e)` | `ginertia.WithErrors(c, errs); ginertia.Back(c)` |
| `$request->validate()` | `ginertia.ValidationErrors(c.ShouldBind(&in), in)` |
| `session()->flash('k', v)` | `ginertia.Flash(c, "k", v)` → `page.flash.k` |
| `redirect('/users')` | `ginertia.Redirect(c, "/users")` |
| `Inertia::location($url)` | `ginertia.Location(c, url)` |
| `Inertia::encryptHistory()` / `clearHistory()` | `ginertia.EncryptHistory(c, true)` / `ginertia.ClearHistory(c)` |
| `view()->with(...)` | `ginertia.ViewData(c, "title", "...")` |
| `VerifyCsrfToken` | `ginertia.CSRF(ginertia.CSRFConfig{Secret: key})` |
| `laravel-vite-plugin` | `vite-plugin-ginertia.js` (copied from `example/`) |

---

## 2. Project layout

Recommended layout (matches the example app and all defaults):

```
myapp/
├── main.go
├── handlers.go
├── views/
│   └── app.html                 # root template (Config.RootView)
├── frontend/
│   ├── app.js                   # client entry (Vite input)
│   ├── ssr.js                   # optional SSR entry
│   ├── Layout.svelte
│   ├── lib/ginertia-realtime.js # optional: realtime client (§18), copied from realtime/client/
│   └── Pages/
│       ├── Home.svelte          # Render(c, "Home", ...)
│       └── Users/
│           └── Index.svelte     # Render(c, "Users/Index", ...)
├── public/
│   ├── .gitkeep                 # keeps public/ present for go:embed
│   ├── hot                      # written by Vite in dev (gitignored)
│   └── build/                   # vite build output (gitignored)
│       └── .vite/manifest.json
├── bootstrap/ssr/ssr.js         # vite build --ssr output (gitignored)
├── vite.config.js
├── vite-plugin-ginertia.js
└── package.json
```

**Component naming rule:** the string passed to `Render` is resolved by the client's `resolve` function. With the standard resolver, `"Users/Index"` → `./Pages/Users/Index.svelte`. The server never checks that the component exists.

Suggested `.gitignore`:

```
node_modules/
public/build/
public/hot
bootstrap/
```

---

## 3. Installation

```bash
go get github.com/java1001/ginertia
npm i -D vite @sveltejs/vite-plugin-svelte svelte @inertiajs/svelte
```

Copy `example/vite-plugin-ginertia.js` into the project root. It is not published to npm.

`package.json` scripts:

```json
{
  "type": "module",
  "scripts": {
    "dev": "vite",
    "build": "vite build && vite build --ssr",
    "ssr": "node bootstrap/ssr/ssr.js"
  }
}
```

Drop `&& vite build --ssr` and the `ssr` script if you don't use SSR.

---

## 4. Minimal working app

### `main.go`

```go
package main

import (
	"embed"
	"io/fs"
	"log"
	"net/http"
	"os"

	"github.com/gin-gonic/gin"
	"github.com/java1001/ginertia"
)

//go:embed views all:public
var embedded embed.FS

func main() {
	prod := os.Getenv("APP_ENV") == "production"

	// Dev: read views and manifest from disk. Prod: from the binary.
	var files fs.FS = os.DirFS(".")
	if prod {
		files = embedded
		gin.SetMode(gin.ReleaseMode)
	}

	key := []byte(os.Getenv("APP_KEY")) // same value on every instance

	inertia := ginertia.MustNew(ginertia.Config{
		RootView:       "views/app.html",
		RootFS:         files,
		ReloadRootView: !prod,
		Vite:           &ginertia.Vite{FS: files, DisableDev: prod},
		Flash:          &ginertia.CookieFlashStore{Secret: key, Secure: prod},
	})
	inertia.Share("appName", "My App")

	r := gin.Default()
	build, _ := fs.Sub(files, "public/build")
	r.StaticFS("/build", http.FS(build))

	r.Use(ginertia.CSRF(ginertia.CSRFConfig{Secret: key, Secure: prod}))
	r.Use(inertia.Middleware())

	r.GET("/", func(c *gin.Context) {
		ginertia.Render(c, "Home", gin.H{"message": "Hello from Go"})
	})

	log.Fatal(r.Run(":8080"))
}
```

### `views/app.html`

```html
<!doctype html>
<html lang="en">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  {{ if not .inertiaHead }}<title>{{ if .title }}{{ .title }} · {{ end }}My App</title>{{ end }}
  {{ vite "frontend/app.js" }}
  {{ .inertiaHead }}
</head>
<body>
  {{ .inertia }}
</body>
</html>
```

### `vite.config.js`

```js
import { defineConfig } from 'vite'
import { svelte } from '@sveltejs/vite-plugin-svelte'
import ginertia from './vite-plugin-ginertia.js'

export default defineConfig({
  plugins: [
    svelte(),
    ginertia({ input: 'frontend/app.js', ssr: 'frontend/ssr.js' }),
  ],
})
```

### `frontend/app.js`

```js
import { createInertiaApp, router } from '@inertiajs/svelte'
import Layout from './Layout.svelte'

// Drop prefetched pages when the server clears history (logout).
router.on('navigate', (event) => {
  if (event.detail.page.clearHistory) router.flushAll()
})

createInertiaApp({
  resolve: (name) => {
    const pages = import.meta.glob('./Pages/**/*.svelte', { eager: true })
    const page = pages[`./Pages/${name}.svelte`]
    if (!page) throw new Error(`Page not found: ${name}`)
    return page
  },
  layout: () => Layout,
})
```

### `frontend/Pages/Home.svelte`

```svelte
<script>
  let { message } = $props()
</script>
<h1>{message}</h1>
```

### Run

```bash
# Development (two terminals)
npm run dev        # Vite + HMR, writes public/hot
go run .           # http://localhost:8080

# Production
npm run build
APP_ENV=production go build -o app . && APP_ENV=production APP_KEY=... ./app
```

### Vue / React entry points

The Go side is identical. Only the client package, the Vite framework plugin and the entry file change. These are standard Inertia client setups and are not covered by ginertia's own test suite.

```js
// frontend/app.js — Vue 3 (npm i -D @vitejs/plugin-vue vue @inertiajs/vue3)
import { createApp, h } from 'vue'
import { createInertiaApp } from '@inertiajs/vue3'

createInertiaApp({
  resolve: (name) => import.meta.glob('./Pages/**/*.vue', { eager: true })[`./Pages/${name}.vue`],
  setup({ el, App, props, plugin }) {
    createApp({ render: () => h(App, props) }).use(plugin).mount(el)
  },
})
```

```jsx
// frontend/app.jsx — React (npm i -D @vitejs/plugin-react react react-dom @inertiajs/react)
import { createRoot } from 'react-dom/client'
import { createInertiaApp } from '@inertiajs/react'

createInertiaApp({
  resolve: (name) => import.meta.glob('./Pages/**/*.jsx', { eager: true })[`./Pages/${name}.jsx`],
  setup({ el, App, props }) {
    createRoot(el).render(<App {...props} />)
  },
})
```

For React, use `{{ vite "frontend/app.jsx" }}` in the root view and `input: 'frontend/app.jsx'` in the Vite plugin.

---

## 5. Engine and Config

```go
func New(cfg Config) (*Engine, error)
func MustNew(cfg Config) *Engine // panics on error
```

`New` applies defaults and parses the root template immediately. It returns an error if the root view cannot be read or parsed.

```go
type Config struct {
	RootView       string                          // default "views/app.html"
	RootFS         fs.FS                           // read RootView from here; nil = os.ReadFile
	ReloadRootView bool                            // re-parse the template on every full page load (dev)
	Funcs          template.FuncMap                // extra funcs for the root template

	Version     string                             // asset version
	VersionFunc func() string                      // wins over Version

	Vite  *Vite                                    // enables {{ vite }} / {{ viteAsset }}
	SSR   *SSR                                     // enables server-side rendering
	Flash FlashStore                               // default &CookieFlashStore{} (random key)

	EncryptHistory bool                            // global default for page.encryptHistory
	ContainerID    string                          // default "app"
	Marshal        func(v any) ([]byte, error)     // default encoding/json.Marshal
	ErrorHandler   func(c *gin.Context, err error) // default: c.Error(err) + 500, empty body
}
```

### Asset version resolution (`Engine.Version()`)

Evaluated in this order:

1. `VersionFunc()` if set.
2. `Version` if non-empty.
3. `""` if `Vite` is nil or Vite is in dev mode.
4. Otherwise the hex md5 of the Vite manifest file, **computed once per process** and cached.

Because the manifest hash is cached, a process must be restarted after a new `vite build` for the version to change. This is the normal deploy flow.

### Engine methods

```go
func (e *Engine) Middleware() gin.HandlerFunc
func (e *Engine) Share(key string, value any)        // global shared prop, goroutine-safe
func (e *Engine) Version() string
func (e *Engine) Render(c *gin.Context, component string, props map[string]any)
func (e *Engine) BuildPage(c *gin.Context, component string, props map[string]any) (*Page, error)
```

`Engine` is safe for concurrent use. Create one per application and reuse it.

---

## 6. Middleware and request lifecycle

```go
r.Use(inertia.Middleware())
```

**Must be registered before any route that calls `Render`, `Share(c, …)`, `Flash`, `WithErrors`, `ViewData`, `EncryptHistory` or `ClearHistory`.** Otherwise these functions panic with `ginertia: Middleware() is not registered on this route`.

Recommended order:

```go
r.Use(ginertia.CSRF(...))      // 1. CSRF (optional but recommended)
r.Use(sessions.Sessions(...))  // 2. your session middleware, if a server-side FlashStore needs it
r.Use(inertia.Middleware())    // 3. ginertia
r.Use(auth.ShareUser)          // 4. middleware that calls ginertia.Share(c, ...)
```

### What the middleware does, per request

Before the handler:

1. Creates per-request state and stores it in the Gin context (key `"ginertia.state"`).
2. Appends `X-Inertia` to the `Vary` response header (never overwrites existing values).
3. Reads (and consumes) flash data from the `FlashStore`, **unless** the request has `Purpose: prefetch` or is a stream (`IsStream`: `Upgrade: websocket` or `Accept: text/event-stream`), so a prefetch or an EventSource reconnect can never swallow a toast or validation errors.
4. If the request is an Inertia `GET` (`X-Inertia: true`) and `X-Inertia-Version` ≠ `Engine.Version()`:
   - re-writes any consumed flash data so it survives the reload,
   - responds `409 Conflict` with `X-Inertia-Location: <request URI>` (relative URL; leading slashes collapsed so `//evil.example` becomes `/evil.example`),
   - aborts. The client then performs a full page load.

After the handler:

5. If the request is an Inertia request, the response status is `302`, nothing has been written yet, and the method is `PUT`, `PATCH` or `DELETE`, the status is rewritten to `303 See Other`. This makes a plain `c.Redirect(http.StatusFound, …)` safe.

### `IsInertia` / `IsStream`

```go
func IsInertia(c *gin.Context) bool // X-Inertia header == "true"
func IsStream(c *gin.Context) bool  // WebSocket upgrade or EventSource (Accept: text/event-stream)
```

---

## 7. Rendering

```go
func Render(c *gin.Context, component string, props map[string]any)
```

`gin.H` and `ginertia.Props` (`= map[string]any`) both work. `nil` props are allowed.

Behavior:

- Builds the page object (see `BuildPage` below). If a prop resolver returns an error or marshaling fails, `Config.ErrorHandler` is called (default: 500 with an empty body; the error is recorded via `c.Error`).
- **Inertia request:** responds `200`, `Content-Type: application/json; charset=utf-8`, header `X-Inertia: true`, body = page JSON.
- **Normal request:** renders the root template and responds `200`, `Content-Type: text/html; charset=utf-8`.

After `Render`, do not write to the response again.

### `BuildPage`

```go
func (e *Engine) BuildPage(c *gin.Context, component string, props map[string]any) (*Page, error)
```

Builds the `*Page` without writing a response. Useful in tests or for custom responses. Side effect: consumes outgoing flash data set during this request (see §11).

Prop merge order (later wins):

1. Global shared props (`Engine.Share`)
2. Request shared props (`ginertia.Share(c, …)`)
3. Props passed to `Render`
4. `errors` is added automatically as `Always(map)` **only if** no prop named `errors` exists.

`sharedProps` in the page object lists the keys from steps 1–2 (sorted). Props are resolved in sorted key order.

### `Page` (the page object)

```go
type Page struct {
	Component      string                   `json:"component"`
	Props          Props                    `json:"props"`
	URL            string                   `json:"url"`            // request URI incl. query, leading slashes collapsed
	Version        string                   `json:"version"`
	EncryptHistory bool                     `json:"encryptHistory"`
	ClearHistory   bool                     `json:"clearHistory"`
	Flash          map[string]any           `json:"flash"`
	SharedProps    []string                 `json:"sharedProps,omitempty"`
	MergeProps     []string                 `json:"mergeProps,omitempty"`
	PrependProps   []string                 `json:"prependProps,omitempty"`
	DeepMergeProps []string                 `json:"deepMergeProps,omitempty"`
	MatchPropsOn   []string                 `json:"matchPropsOn,omitempty"`
	DeferredProps  map[string][]string      `json:"deferredProps,omitempty"`
	OnceProps      map[string]OnceMeta      `json:"onceProps,omitempty"`
	ScrollProps    map[string]ScrollMetaOut `json:"scrollProps,omitempty"`
}
```

Example JSON response:

```json
{
  "component": "Users/Index",
  "props": {
    "appName": "My App",
    "auth": { "user": { "email": "a@b.c", "name": "a" } },
    "errors": {},
    "users": [{ "id": 1, "name": "An" }],
    "page": 1,
    "hasMore": true
  },
  "url": "/users",
  "version": "4f1c0c2b9d0e…",
  "encryptHistory": true,
  "clearHistory": false,
  "flash": {},
  "sharedProps": ["appName", "auth"],
  "mergeProps": ["users"],
  "matchPropsOn": ["users.id"],
  "deferredProps": { "default": ["stats"] }
}
```

**Everything in `props` is sent to the browser** and serialized with `Config.Marshal` (struct `json` tags apply). Never pass structs with secret fields; use `json:"-"` or map to a DTO.

---

## 8. Props: values, resolvers and prop types

### 8.1 Plain values and resolvers

A prop value is either a plain value or a **resolver function**. Resolvers run only if the prop is actually included in the response, so expensive work is skipped on partial reloads that don't request it.

Accepted resolver signatures:

```go
func() any
func() (any, error)
func(*gin.Context) any
func(*gin.Context) (any, error)
// plus any typed equivalent, via reflection:
func() []User
func(*gin.Context) (*User, error)
```

Rules for typed funcs: zero args or exactly one `*gin.Context` arg; one return value, or two where the second is `error`. Any other function signature makes `Render` fail with `ginertia: unsupported resolver <type>` (→ `ErrorHandler`, 500). Non-function values pass through unchanged.

```go
ginertia.Render(c, "Dashboard", gin.H{
	"user":   user,                                         // plain value
	"time":   func() string { return time.Now().String() }, // typed resolver
	"orders": func(c *gin.Context) ([]Order, error) {       // may fail → 500
		return repo.Orders(c.Request.Context(), userID)
	},
})
```

### 8.2 Prop type wrappers

```go
func Optional(resolver any) OptionalProp
func Lazy(resolver any) OptionalProp           // alias of Optional
func Always(value any) AlwaysProp
func Defer(resolver any, group ...string) DeferProp
func (p DeferProp) Merge() DeferProp
func (p DeferProp) DeepMerge() DeferProp
func Merge(value any) MergeProp
func DeepMerge(value any) MergeProp
func (p MergeProp) Prepend() MergeProp
func (p MergeProp) MatchOn(fields ...string) MergeProp
func Once(resolver any) OnceProp
func (p OnceProp) Until(ttl time.Duration) OnceProp
func Scroll(value any, meta ScrollMeta) ScrollProp
func ScrollPage(items any, page int, hasMore bool) ScrollProp
func (p ScrollProp) Wrapper(key string) ScrollProp
func (p ScrollProp) PageName(name string) ScrollProp
func (p ScrollProp) MatchOn(fields ...string) ScrollProp
```

The wrapped value of any wrapper may itself be a plain value or a resolver.

### 8.3 Inclusion rules

A request is **partial** when it is an Inertia request **and** `X-Inertia-Partial-Component` equals the component being rendered. If the component name differs (e.g. the user navigated elsewhere), the request is treated as a normal visit.

On a partial request, for every prop **except `Always`**:

- if `X-Inertia-Partial-Data` (`only`) is non-empty and the key is not in it → omitted;
- if the key is in `X-Inertia-Partial-Except` (`except`) → omitted.

Then, per type:

| Type | Normal visit | Partial visit (passes only/except) | Page metadata emitted |
|---|---|---|---|
| plain value / resolver | sent | sent | — |
| `Always(v)` | sent | **always sent**, ignores only/except | — |
| `Optional(fn)` | **omitted** | sent | — |
| `Defer(fn, group)` | **omitted**, resolver not run | sent | normal visit: `deferredProps[group]` += key. Partial visit with `.Merge()`/`.DeepMerge()`: `mergeProps`/`deepMergeProps` += key (unless key in `X-Inertia-Reset`) |
| `Merge(v)` | sent | sent | `mergeProps` (or `prependProps` with `.Prepend()`, `deepMergeProps` for `DeepMerge`) += key; `matchPropsOn` += `key.field` per `MatchOn` field. Skipped if key in `X-Inertia-Reset` |
| `Once(fn)` | sent, unless key in `X-Inertia-Except-Once-Props` | same; but if the key is explicitly in `only`, it is sent even when the client already holds it | `onceProps[key] = {prop, expiresAt}`; `expiresAt` = now + TTL in Unix ms, or `null` without `Until` |
| `Scroll(...)` / `ScrollPage(...)` | sent | sent | `scrollProps[key] = {pageName, previousPage, nextPage, currentPage, reset}`; `mergeProps` (or `prependProps` if `X-Inertia-Infinite-Scroll-Merge-Intent: prepend`) += `key.<wrapper>`; `matchPropsOn` += `key.<wrapper>.field`. Merge metadata skipped if key in `X-Inertia-Reset` |

Defer groups: default group is `"default"`. Props in the same group are fetched by the client in one request.

`Optional` and `Defer` are **not** access control: any client can request them with a partial reload. Check permissions in the handler.

### 8.4 Scroll props in detail

```go
type ScrollMeta struct {
	PageName     string `json:"pageName"`     // query param, default "page"
	PreviousPage any    `json:"previousPage"` // nil = no previous page
	NextPage     any    `json:"nextPage"`     // nil = no next page
	CurrentPage  any    `json:"currentPage"`
}
```

`ScrollPage(items, page, hasMore)` produces value `{"data": items}` and meta: `CurrentPage = page`, `PreviousPage = page-1` if `page > 1`, `NextPage = page+1` if `hasMore`. To know `hasMore`, fetch `perPage+1` rows.

`Scroll(value, meta)` is for cursor pagination or custom shapes. `value` must contain the items array under the wrapper key (default `"data"`; change with `.Wrapper("items")`). Page identifiers may be ints or cursor strings.

---

## 9. Shared props

```go
inertia.Share("appName", "My App")                       // global, every page, every request
inertia.Share("locale", func(c *gin.Context) any {       // global resolver, evaluated per request
	return c.GetHeader("Accept-Language")
})

ginertia.Share(c, "auth", gin.H{"user": currentUser})    // current request only
```

- `Engine.Share` is goroutine-safe and is normally called at startup.
- `ginertia.Share(c, …)` is normally called from middleware registered **after** `inertia.Middleware()`.
- Props passed to `Render` override shared props with the same key.
- Shared keys are listed in `page.sharedProps`.
- On the client: `page.props.appName` (Svelte: `import { page } from '@inertiajs/svelte'`).

---

## 10. Redirects

```go
func Redirect(c *gin.Context, location string)
func Back(c *gin.Context, fallback ...string)
func Location(c *gin.Context, target string)
func IsLocalURL(target string) bool
```

### `Redirect`

Internal redirect. Status `302` for `GET`, `303` for any other method (Inertia requires 303 after non-GET so the browser follows with GET). Calls `c.Abort()`.

A plain `c.Redirect(http.StatusFound, "/users")` also works after PUT/PATCH/DELETE: the middleware upgrades it to 303 for Inertia requests.

### `Back`

Redirects to the `Referer`, or to `fallback` (default `"/"`). The referer is followed only if:

- it has the same host as the request and an `http`/`https` scheme, **or** it is a path-only reference starting with `/`;
- the resulting path does not start with `//` or `/\` (protocol-relative).

The redirect target is reduced to path + query. Cross-site referers fall back.

### `Location`

Forces a full browser navigation (`window.location`). Use it for external URLs, OAuth providers, file downloads or non-Inertia pages.

- Inertia request → `409` + `X-Inertia-Location: <target>`, aborted.
- Normal request → `302` to target, aborted.
- Rejected with `500` (error recorded via `c.Error`) if the URL fails to parse or its scheme is not empty/`http`/`https` (e.g. `javascript:`).
- **The host is not restricted** (`//evil.example` and `https://evil.example` are accepted — that is the point of `Location`). Never pass user input such as `?next=` / `?redirect=` straight to `Location` or `Redirect`: that is an open redirect. Validate it first:

```go
func IsLocalURL(target string) bool
```

`IsLocalURL` is true only for paths on this site (`/dashboard`, `/a?b=c`); it rejects absolute URLs, `//host`, `/\host`, `\\host`, schemes and control characters (browsers strip tabs/newlines, turning `/\t/evil` into `//evil`).

```go
next := c.Query("next")
if !ginertia.IsLocalURL(next) {
	next = "/dashboard"
}
ginertia.Redirect(c, next)
```

---

## 11. Validation errors and flash data

```go
func WithErrors[V any](c *gin.Context, errs map[string]V)
func Flash(c *gin.Context, key string, value any)
func ValidationErrors(err error, obj any, msg ...MessageFunc) map[string]string

type MessageFunc func(fe validator.FieldError, field string) string
var DefaultMessage MessageFunc
```

### How it flows

1. A handler calls `WithErrors` and/or `Flash`, then redirects (`Back` / `Redirect`).
2. The data is written immediately to the `FlashStore` (default: signed cookie).
3. On the next request, the middleware reads and deletes it.
4. `Render` exposes errors as the `errors` prop (always present, `{}` when empty) and flash data as `page.flash`.

If you call `WithErrors`/`Flash` and then `Render` **in the same request** (no redirect), the data is included in that response and the store entry is cleared.

Flash data also survives: a 409 version-mismatch reload, prefetch requests (`Purpose: prefetch` does not consume it), and stream requests (SSE / WebSocket, see `IsStream`).

### `WithErrors`

Accepts any `map[string]V` (`map[string]string`, `map[string][]string`, …). Calling it again in the same request replaces the previous errors.

Error bags: if the request has `X-Inertia-Error-Bag: <bag>` (set by `useForm` / router option `errorBag`), errors are nested as `errors[<bag>][field]`.

### `Flash`

Sets `page.flash[key] = value` for the next page. Multiple keys accumulate.

Client side:

```svelte
<script>
  import { page, router } from '@inertiajs/svelte'
  // read: page.flash.success
  // or react to it:
  $effect(() => router.on('flash', (e) => showToast(e.detail.flash.success)))
</script>
```

### `ValidationErrors`

Converts the error from `c.ShouldBind(&in)` / `c.ShouldBindJSON(&in)` into `field → message`:

- `err == nil` → returns `nil`.
- Not a `validator.ValidationErrors` (malformed JSON, type mismatch, …) → `{"_": "The request could not be read."}`. The raw parser error is never exposed.
- Field names come from the `form` tag, then the `json` tag, then the Go field name. Nested structs → `address.city`; slices → `tags.0.label`. The root struct name is dropped.
- Only the first failing rule per field is kept.
- `obj` may be the struct value or a pointer to it.

Built-in messages (`DefaultMessage`): `required`, `email`, `url`/`http_url`, `min`/`gte`, `max`/`lte` (string/slice → "characters"), `len`, `oneof`, `eqfield`; anything else → `"The <field> is invalid."`. Underscores in field names become spaces.

Custom messages, per call or app-wide:

```go
msg := func(fe validator.FieldError, field string) string {
	switch fe.Tag() {
	case "required":
		return field + " là bắt buộc."
	}
	return ginertia.DefaultMessage(fe, field)
}

ginertia.ValidationErrors(err, in, msg) // this call only
ginertia.DefaultMessage = msg           // app-wide (set once at startup)
```

### Full form example

```go
type UserForm struct {
	Name  string `json:"name"  form:"name"  binding:"required,min=2,max=50"`
	Email string `json:"email" form:"email" binding:"required,email"`
	Role  string `json:"role"  form:"role"  binding:"required,oneof=admin editor viewer"`
}

func (h *handlers) usersStore(c *gin.Context) {
	var in UserForm
	if err := c.ShouldBind(&in); err != nil {
		ginertia.WithErrors(c, ginertia.ValidationErrors(err, in))
		ginertia.Back(c)
		return
	}
	if h.store.emailTaken(in.Email) {
		ginertia.WithErrors(c, map[string]string{"email": "This email is already taken."})
		ginertia.Back(c)
		return
	}
	u := h.store.create(in)
	ginertia.Flash(c, "success", "Created "+u.Name+".")
	ginertia.Redirect(c, "/users")
}
```

```svelte
<script>
  import { useForm } from '@inertiajs/svelte'
  let { user } = $props()
  const form = useForm(() => ({ name: user?.name ?? '', email: user?.email ?? '', role: user?.role ?? 'viewer' }))
  function submit(e) {
    e.preventDefault()
    user ? form.put(`/users/${user.id}`) : form.post('/users')
  }
</script>

<form onsubmit={submit} novalidate>
  <input bind:value={form.name} />
  {#if form.errors.name}<small>{form.errors.name}</small>{/if}
  <input type="email" bind:value={form.email} />
  {#if form.errors.email}<small>{form.errors.email}</small>{/if}
  <button disabled={form.processing}>Save</button>
</form>
```

`useForm` sends JSON; the `<Form>` component sends form data. `c.ShouldBind` handles both (by `Content-Type`), which is why tags include both `json` and `form`.

---

## 12. History encryption

```go
func EncryptHistory(c *gin.Context, encrypt bool) // per response; overrides Config.EncryptHistory
func ClearHistory(c *gin.Context)
```

- `Config.EncryptHistory = true` turns it on globally. `EncryptHistory(c, …)` overrides it for the current response (typically from an auth middleware for logged-in routes).
- `ClearHistory(c)` sets `page.clearHistory = true` on the current response **and** stores it in the flash store, so it also applies to the page after a redirect (e.g. logout → redirect to `/login`).

Logout pattern:

```go
func logout(c *gin.Context) {
	sessions.Logout(c)
	ginertia.ClearHistory(c)
	ginertia.Redirect(c, "/login")
}
```

And on the client (prefetch cache is client-side and must be flushed there):

```js
router.on('navigate', (e) => { if (e.detail.page.clearHistory) router.flushAll() })
```

---

## 13. Root template and ViewData

The root view is an `html/template`. Data available in it:

| Key | Type | Content |
|---|---|---|
| `.inertia` | `template.HTML` | CSR: `<script data-page="<ContainerID>" type="application/json">{page JSON}</script><div id="<ContainerID>"></div>`. SSR: the SSR body |
| `.inertiaHead` | `template.HTML` | SSR head tags joined by newlines; empty without SSR |
| `.page` | `*ginertia.Page` | the page object (e.g. `{{ .page.Component }}`, `{{ .page.Props.appName }}`) |
| any `ViewData` key | any | values set with `ginertia.ViewData` |

`page`, `inertia` and `inertiaHead` are set after `ViewData` values, so they cannot be overridden.

Template functions:

| Function | Description |
|---|---|
| `{{ vite "frontend/app.js" }}` | Script/style tags for one or more entries (dev server or manifest). Errors if `Config.Vite` is nil |
| `{{ viteAsset "frontend/img/logo.png" }}` | Public URL of an asset processed by Vite |
| anything in `Config.Funcs` | your own functions (can override the two above) |

```go
func ViewData(c *gin.Context, key string, value any)
```

`ViewData` passes data to the root template only, never to the component. Use it for `<title>`, meta tags or Open Graph tags on the first page load:

```go
ginertia.ViewData(c, "title", "Users")
ginertia.Render(c, "Users/Index", props)
```

`ReloadRootView: true` re-reads and re-parses the template on every HTML response (development). Otherwise it is parsed once in `New`.

---

## 14. Vite integration

```go
type Vite struct {
	DisableDev   bool   // never use the dev server (ignore HotFile/DevURL) — set it in production
	HotFile      string // default "public/hot"
	DevURL       string // force dev mode, e.g. "http://localhost:5173"
	BaseURL      string // public URL of the build dir, default "/build/"
	ManifestPath string // default "public/build/.vite/manifest.json"
	FS           fs.FS  // read the manifest from here (e.g. embed.FS) instead of disk
}

func (v *Vite) IsDev() bool
func (v *Vite) Tags(entries ...string) (template.HTML, error)
func (v *Vite) Asset(path string) (string, error)
```

### Dev mode vs build mode

Dev mode is on when `DevURL` is set **or** the hot file exists, unless `DisableDev` is true. The hot file is always read **from the working directory on disk** (`os.ReadFile`), even when `FS` is set.

> **Production: set `DisableDev: true`.** Otherwise a stale `public/hot` next to the binary (left by a SIGKILLed Vite, copied by a deploy script, or written by anyone with write access to that directory) switches every page to load its JavaScript from the URL inside that file. With `DisableDev` the manifest is always used and the hot file is never read.

- **Dev:** `Tags` emits `<script type="module" src="<dev>/@vite/client">` plus one tag per entry (`<link rel="stylesheet">` for `.css`, module script otherwise). `Version()` is `""`.
- **Build:** `Tags` reads the manifest (from `FS` if set, else disk; cached after first read) and emits, in order: all CSS `<link rel="stylesheet">` (entry CSS + CSS of imported chunks, de-duplicated), `<link rel="modulepreload">` for imported chunks, and `<script type="module">` for each entry. URLs are prefixed with `BaseURL`.

Errors:
- manifest missing → `ginertia: vite manifest not found (run `vite build` or start `vite`)`
- entry not in manifest → `ginertia: "<entry>" is not in the vite manifest (add it to build.rollupOptions.input)`

Serve the build directory at `BaseURL`:

```go
build, _ := fs.Sub(files, "public/build")
r.StaticFS("/build", http.FS(build))
```

### `vite-plugin-ginertia.js` options

```js
ginertia({
  input: 'frontend/app.js',   // client entry (string or array)
  ssr: 'frontend/ssr.js',     // SSR entry, used by `vite build --ssr`
  publicDir: 'public',
  buildDir: 'build',          // → public/build, base /build/
  hotFile: 'public/hot',      // default publicDir/hot
  ssrOutDir: 'bootstrap/ssr',
})
```

What it configures:
- `base`: `/build/` for builds, `''` in dev.
- `publicDir: false` (Vite's public dir is disabled; serve static files from Gin).
- Dev server: `strictPort`, `cors: true`, `origin: http://localhost:<port>` so assets load from Vite, not Gin.
- Build: `manifest: true`, output `public/build`; SSR build: no manifest, output `bootstrap/ssr`.
- Writes the dev server URL to `public/hot` when Vite starts listening; deletes it on exit (SIGINT/SIGTERM/SIGHUP).

If Vite is killed with SIGKILL, `public/hot` may remain and the Go server will keep using dev mode. Delete it manually (in production `DisableDev: true` makes this harmless).

---

## 15. Server-side rendering (SSR)

```go
type SSR struct {
	URL     string                          // default "http://127.0.0.1:13714"
	Timeout time.Duration                   // default 2s
	Client  *http.Client                    // default http.DefaultClient
	OnError func(c *gin.Context, err error) // e.g. log it
}
```

```go
cfg.SSR = &ginertia.SSR{OnError: func(c *gin.Context, err error) { log.Println("ssr:", err) }}
```

On every **non-Inertia** (HTML) response, the engine POSTs the page JSON to `<URL>/render` with `Content-Type: application/json` and expects `200` with `{"head": [string], "body": string}`.

- Success: `.inertia` = `body`, `.inertiaHead` = `head` joined with `\n`.
- Any failure (connection error, timeout, non-200, invalid JSON, empty body): `OnError` is called if set, and the page falls back to normal client-side rendering. A dead or hanging SSR server never breaks the site; worst case adds `Timeout` latency.
- Inertia JSON responses never call SSR.

SSR entry (`frontend/ssr.js`, Svelte):

```js
import { createInertiaApp } from '@inertiajs/svelte'
import createServer from '@inertiajs/svelte/server'
import { render } from 'svelte/server'
import Layout from './Layout.svelte'

createServer((page) =>
  createInertiaApp({
    page,
    resolve: (name) => import.meta.glob('./Pages/**/*.svelte', { eager: true })[`./Pages/${name}.svelte`],
    layout: () => Layout,
    setup: ({ App, props }) => render(App, { props }),
  }),
)
```

Run:

```bash
npm run build                 # client + SSR bundles
node bootstrap/ssr/ssr.js &   # listens on 13714
./app                         # with cfg.SSR set
```

In the root template, render a fallback `<title>` only when there is no SSR head: `{{ if not .inertiaHead }}<title>…</title>{{ end }}`.

---

## 16. CSRF protection

```go
type CSRFConfig struct {
	Secret         []byte                    // required (panics if empty); same on every instance
	CookieName     string                    // default "XSRF-TOKEN"
	HeaderName     string                    // default "X-XSRF-TOKEN"
	FormField      string                    // default "_token" (used when the header is absent)
	Secure         bool                      // cookie Secure flag; auto-on for TLS requests
	TrustedOrigins []string                  // extra origins allowed to POST, "https://admin.example.com"
	Skip           func(c *gin.Context) bool // bypass all checks (e.g. webhooks)
	OnFailure      func(c *gin.Context)      // default: 419 (Laravel's "Page Expired")
}

func CSRF(cfg CSRFConfig) gin.HandlerFunc
```

Unsafe requests (anything except `GET`, `HEAD`, `OPTIONS`, `TRACE`) must pass **two independent checks**.

**1. Origin check** (same logic as Go 1.25's `http.CrossOriginProtection`):

- `Sec-Fetch-Site: same-origin` or `none` → passes.
- `Sec-Fetch-Site: same-site` or `cross-site` → rejected, unless `Origin` is in `TrustedOrigins`. `same-site` covers sibling subdomains, which matters because a subdomain can plant cookies for your domain ("cookie tossing").
- No `Sec-Fetch-Site` (older browsers): no `Origin` → passes (non-browser client; the token check still applies); `Origin` host equals the request `Host` → passes; otherwise only a trusted origin passes. `Origin: null` is rejected.

`TrustedOrigins` entries must be `scheme://host[:port]` with no path (invalid entries panic at startup). Typical uses: a frontend served from another domain, or a reverse proxy that rewrites `Host` so it no longer matches the browser's `Origin` (configure the proxy to preserve `Host` when possible).

**2. Signed double-submit token:**

- Token = `nonce.HMAC-SHA256(secret, "ginertia-csrf:"+nonce)`, nonce = 32 random bytes (base64url).
- Safe methods (`GET`, `HEAD`, `OPTIONS`, `TRACE`): if no valid token cookie exists, a new one is issued. The cookie is readable by JS (`HttpOnly: false`, `SameSite=Lax`) on purpose.
- Unsafe methods: the token from the header (or form field `_token`) must equal the cookie and the cookie must have a valid signature. On failure → `OnFailure` (default `419`), and a fresh cookie is issued if the old one was missing/invalid so the next attempt succeeds.
- No frontend code needed: the Inertia client (axios-style XSRF handling) copies `XSRF-TOKEN` into `X-XSRF-TOKEN` automatically.

Handle 419 on the client, e.g. reload the page or show "session expired":

```js
router.on('httpException', (event) => {
  if (event.detail.response.status === 419) { /* reload or show message */ }
})
```

Plain HTML forms (non-Inertia) must include the token in a `_token` field.

When the header is absent, the middleware reads `_token` with `c.PostForm`, which parses the request body (multipart: up to Gin's `MaxMultipartMemory` in RAM, the rest in temp files) before the token is checked. Cross-origin browser requests are rejected earlier by the origin check, but a non-browser client can still make the server parse a large body. Put a body size limit in front of `CSRF` on routes that do not need large uploads:

```go
r.Use(func(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20) // 1 MB
	c.Next()
})
r.Use(ginertia.CSRF(...))
```

`Secure` is only switched on automatically for direct TLS connections. Behind a TLS-terminating proxy (nginx, Cloudflare, a load balancer) set `Secure: true` explicitly — the same applies to `CookieFlashStore.Secure`.

The token is not bound to a user session. On its own, a double-submit token can be defeated by a sibling subdomain that plants its own validly signed `XSRF-TOKEN` cookie; the origin check above closes that hole for every modern browser (all of them send `Sec-Fetch-Site`). `security_test.go` and `example/e2e/csrf.py` reproduce that attack and assert it gets 419.

Excluding webhooks:

```go
r.Use(ginertia.CSRF(ginertia.CSRFConfig{
	Secret: key,
	Skip:   func(c *gin.Context) bool { return strings.HasPrefix(c.Request.URL.Path, "/webhooks/") },
}))
```

---

## 17. Flash stores

```go
type FlashData struct {
	Errors       map[string]any `json:"e,omitempty"`
	Flash        map[string]any `json:"f,omitempty"`
	ClearHistory bool           `json:"c,omitempty"`
}

type FlashStore interface {
	// Read returns the stored data and removes it from the store.
	Read(c *gin.Context) (*FlashData, error)
	// Write stores data for the next request; nil (or empty data) clears it.
	Write(c *gin.Context, data *FlashData) error
}
```

### `CookieFlashStore` (default)

```go
type CookieFlashStore struct {
	Name   string // default "ginertia_flash"
	Secret []byte // HMAC key; if empty, a random key is generated at startup
	Path   string // default "/"
	Domain string
	Secure bool          // auto-on for TLS requests; set true behind a TLS proxy
	MaxAge time.Duration // cookie lifetime, default 5 minutes
}
```

- Cookie value: `base64url(JSON{d: data, t: issued-at}) + "." + base64url(HMAC-SHA256)`. `HttpOnly`, `SameSite=Lax`, `Max-Age` = `MaxAge`.
- The issue time is inside the signed payload: cookies older than `MaxAge` (or dated more than a minute in the future) are rejected. A captured cookie therefore cannot be replayed later, nor planted into another browser by a sibling subdomain ("cookie tossing") outside that window. Cookies written by v0.1.x (no issue time) are rejected once after upgrading.
- Strongest scoping: `Name: "__Host-flash", Secure: true` and no `Domain` — browsers then refuse the cookie over HTTP and from subdomains.
- Tampered or unsigned cookies are rejected (read returns an error; the middleware ignores it).
- Without `Secret`, data is still tamper-proof but does not survive a restart and does not work across multiple instances. **Always set `Secret` in production.**
- Values over ~4000 bytes fail with `ginertia: flash data too large for a cookie, use a server-side FlashStore` (recorded via `c.Error`; the data is dropped). Use a server-side store for large error maps.
- Repeated writes in one response replace the previous `Set-Cookie` for the same cookie (last write wins).

### Custom store example (gin-contrib/sessions)

```go
type SessionFlash struct{}

const flashKey = "_ginertia_flash"

func (SessionFlash) Read(c *gin.Context) (*ginertia.FlashData, error) {
	s := sessions.Default(c)
	raw, ok := s.Get(flashKey).([]byte)
	if !ok {
		return nil, nil
	}
	s.Delete(flashKey)
	if err := s.Save(); err != nil {
		return nil, err
	}
	var d ginertia.FlashData
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, err
	}
	return &d, nil
}

func (SessionFlash) Write(c *gin.Context, d *ginertia.FlashData) error {
	s := sessions.Default(c)
	if d == nil || (len(d.Errors) == 0 && len(d.Flash) == 0 && !d.ClearHistory) {
		s.Delete(flashKey)
	} else {
		b, err := json.Marshal(d)
		if err != nil {
			return err
		}
		s.Set(flashKey, b)
	}
	return s.Save()
}

// Config{Flash: SessionFlash{}} — and register sessions.Sessions(...) BEFORE inertia.Middleware().
```

`Write` may be called several times per request (each `Flash`/`WithErrors`/`ClearHistory` call persists immediately, and `Render` clears consumed data with `Write(c, nil)`), so it must be idempotent.

---

## 18. Realtime (SSE, WebSocket)

Push changes to open pages without polling. The model is Laravel Broadcasting + Echo: a handler changes data and tells a **hub** which Inertia props are stale; every browser subscribed to that **channel** reloads just those props with a normal Inertia partial reload. Authorization, DTOs and validation stay in your Gin handlers: realtime only carries the signal (or a small payload when you need one).

| Piece | Import / file | Notes |
|---|---|---|
| Hub, SSE, WebSocket | `github.com/java1001/ginertia/realtime` | Same module as ginertia. Only dependency: `github.com/coder/websocket` (no transitive deps) |
| Browser client | `realtime/client/ginertia-realtime.js` | Copy into your frontend (like the Vite plugin). No dependencies; works with Svelte, Vue and React |

```
handler ──hub.Reload("users", "users", "stats")──▶ Hub ──(Broker: Redis/NATS, optional)──▶ every instance
                                                     │
                         SSE / WebSocket ◀───────┘  {"channel":"users","event":"reload","reload":["users","stats"]}
                                                     │
browser: ginertia-realtime.js ──router.reload({ only: ["users","stats"] })──▶ GET /users (partial) ──▶ your handler
```

### 18.1 Server setup

```go
import "github.com/java1001/ginertia/realtime"

hub := realtime.New(realtime.Config{
	// Required. Called once per channel when a client subscribes.
	Authorize: func(r *http.Request, channel string) bool {
		c, ok := realtime.GinContext(r) // the request's *gin.Context (SSE / WebSocket)
		if !ok {
			return false
		}
		user, ok := currentUser(c)
		switch {
		case channel == "users":
			return ok
		case strings.HasPrefix(channel, "user."):
			return ok && channel == "user."+strconv.Itoa(user.ID)
		}
		return false
	},
	// Caps streams per client. Set it: without it one client can use every slot.
	ConnectionKey: func(r *http.Request) string {
		c, ok := realtime.GinContext(r)
		if !ok {
			return r.RemoteAddr
		}
		if user, ok := currentUser(c); ok {
			return "user:" + strconv.Itoa(user.ID)
		}
		return "ip:" + c.ClientIP() // not r.RemoteAddr: it includes the port, so every connection would be a new key
	},
})
defer hub.Close()

r.GET("/realtime/sse", hub.SSE())       // Server-Sent Events
r.GET("/realtime/ws", hub.WebSocket())  // WebSocket
```

Register these routes after your session/auth middleware so `Authorize` can see the user. They may sit behind `inertia.Middleware()` and `ginertia.CSRF(...)`: both are GET requests, and the middleware never consumes flash data on stream requests (`ginertia.IsStream`).

Rules for `Authorize`:

- **Look access up each time** (session store, database). Values that middleware put in the context with `c.Set` are fixed when the connection opens, so `c.Get("user")` alone never notices a ban or a removed member, not even with `ReauthorizeInterval`.
- **Read only.** `GinContext` returns a copy of the request's context (`gin.Context.Copy`): read values from it, don't write a response.
- **It may run concurrently** and outside the handler goroutine (WebSocket joins): make it safe for concurrent use.
- **A panic counts as "refused"** and is reported to `OnError` with a stack trace. Set `OnError` to log it; the default ignores it.

`ConnectionKey` returning `""` means "no cap for this client". Behind a proxy, configure `r.SetTrustedProxies(...)` or `c.ClientIP()` is the proxy's address (or, with Gin's default of trusting every proxy, whatever the client claims).

`Config`:

| Field | Default | Meaning |
|---|---|---|
| `Authorize func(r *http.Request, channel string) bool` | — (required, `New` panics without it) | May this client receive events on `channel`? |
| `Broker Broker` | nil | Fan-out between instances (§18.7) |
| `BufferSize int` | 64 | Events queued per connection. A connection that falls further behind is closed; the client reconnects and reloads, so nothing is silently lost |
| `MaxChannels int` | 32 | Channels per connection |
| `Heartbeat time.Duration` | 25s | SSE comment / WebSocket ping interval (keeps proxies from closing idle streams) |
| `WriteTimeout time.Duration` | 10s | Per WebSocket write/ping, and per broker publish |
| `OriginPatterns []string` | none | Extra origins (host patterns, `*.example.com`) allowed to open WebSockets. Same-origin only by default |
| `OnError func(error)` | ignore | Broker errors, encoding errors and panics in `Authorize` |
| `MaxConnections int` | 10000 | Open connections on this instance; beyond it new clients get 503. Negative = unlimited |
| `ConnectionKey func(r) string` | nil | Identifies a client for the per-client cap: the user ID from the session (best) or the IP |
| `MaxConnectionsPerKey int` | 10 (when `ConnectionKey` is set) | Connections per client; beyond it 429. Stops one account or IP from exhausting the server |
| `JoinTimeout time.Duration` | 10s | A WebSocket that joins no channel within this time is closed (1008). Without it, connections that never pass `Authorize` could pile up |
| `ReauthorizeInterval time.Duration` | 0 (off) | Re-run `Authorize` for every joined channel this often; channels no longer allowed are dropped (SSE closes, WebSocket gets `{"type":"error","error":"forbidden"}`) |

Channel names: 1–200 bytes of letters, digits and `. _ - : @ /` (`ValidChannel`). Convention: `users`, `user.42`, `team.7.chat`.

### 18.2 Publishing

```go
hub.Reload("users", "users", "stats")      // reload these props on every subscribed page
hub.Reload("users")                         // no props: reload the whole page
hub.Publish("team.7.chat", "message", msg)  // named event with a JSON payload
hub.Send(realtime.Event{Channel: "users", Name: "user.created", Data: dto, Reload: []string{"users"}})
```

- Publishing never blocks on slow clients and is safe from any goroutine.
- Payloads reach the browser as JSON, like props: never put secrets in them, and prefer `Reload` (the client then fetches through your handler, which applies authorization and DTO mapping).
- The payload is JSON-encoded before `Publish` returns, so changing the value afterwards is safe and never reaches clients.
- **The hub stores nothing.** A client that is offline, reconnecting or not subscribed yet misses the event. Save first, publish second, and reload the prop after a (re)connect (§20.11).
- Errors: `ErrInvalidChannel`, `ErrClosed`, an error if the payload can't be encoded, or the broker's error.

Typical handler:

```go
func (h *handlers) usersStore(c *gin.Context) {
	// ... validate, create
	h.hub.Reload("users", "users", "stats", "hasMore")
	h.hub.Publish("users", "user.created", gin.H{"name": u.Name})
	ginertia.Flash(c, "success", "Created.")
	ginertia.Redirect(c, "/users")
}
```

The user who made the change also receives the event; their page reloads the same props, which is harmless (Inertia merges the responses).

### 18.3 Client

```svelte
<!-- Pages/Users/Index.svelte -->
<script>
  import { router } from '@inertiajs/svelte'
  import { connectRealtime } from '../../lib/ginertia-realtime.js'

  let { users, stats } = $props()

  $effect(() => {
    const rt = connectRealtime({
      router,
      channels: ['users'],
      transport: 'sse',                    // 'sse' | 'websocket'
      reloadOptions: { reset: ['users'] }, // "users" is a ginertia.Merge prop
    })
    rt.on('user.created', (ev) => toast(`${ev.data.name} joined`))
    return () => rt.close()                // closes the stream when leaving the page
  })
</script>
```

Vue (`onMounted` / `onUnmounted`) and React (`useEffect` with a cleanup) work the same way with the `router` from `@inertiajs/vue3` / `@inertiajs/react`.

`connectRealtime(options)`:

| Option | Default | Meaning |
|---|---|---|
| `router` | — | Inertia router; `router.reload` is called for `reload` events |
| `channels` | `[]` | Channels to join |
| `transport` | `'sse'` | `'sse'` or `'websocket'` |
| `url` | `/realtime/sse`, `/realtime/ws` | Endpoint path, or a full `ws(s)://` URL for WebSocket |
| `reloadOptions` | `{}` | Extra `router.reload` options. `reset: [...]` lists `Merge` props that must be replaced, not appended |
| `debounce` | `50` | ms during which reload events are merged into one request |
| `reloadOnReconnect` | `true` | After a reconnect, reload the page props (events may have been missed) |
| `reconnectJitter` | `3000` | That reload is delayed by a random 0–N ms, so a server restart with hundreds of open tabs produces a ramp of requests instead of a spike |
| `onEvent(ev)` | — | Every event |
| `onStatus(s)` | — | `'connecting'`, `'open'`, `'reconnecting'`, `'closed'` |
| `onError(e)` | `console.warn` | `{channel, error}`: `forbidden`, `invalid_channel`, `too_many_channels`, refused connection |

Returned object: `on(event, fn)` (`'*'` for all; returns an unsubscribe function), `join(channel)`, `leave(channel)`, `channels`, `close()`.

Behavior:
- Reload events arriving within `debounce` ms are merged: `Reload("users","users")` + `Reload("users","stats")` → one `router.reload({ only: ['users','stats'] })`.
- `reset` is applied only to props that are being reloaded. A full reload (`Reload(channel)` with no props, or after a reconnect) reloads everything first and then resets the `reset` props in a second request, because Inertia sends `reset` keys as `only` keys.
- `join` / `leave` on SSE reopen the stream with the new channel list. Events published in that gap are not delivered, so the client reloads the page props once the new stream is open (unless `reloadOnReconnect: false`). WebSocket joins in-band, without a gap.
- Without `router` the client never reloads anything: handle missed events yourself with `onStatus` (§20.11).
- SSE reconnects natively (2s retry). WebSocket reconnects with exponential backoff (0.5s → 15s, jittered).
- A refused SSE subscription (403/400/429/503: EventSource gives up on non-200) calls `onError` and is retried slowly (5s → 60s).
- A WebSocket closed with 1008 (policy: no channel allowed, revoked, flooding) is not reconnected; `onError` is called. A WebSocket is only opened once there is at least one channel.

**Svelte: don't read a prop directly inside the `$effect` that opens the stream.** Every reload replaces the props, so the effect would run again, reopen the stream, reload, and loop. Go through `$derived`, which only changes when the value does:

```svelte
let { roomId } = $props()
const channel = $derived(`room.${roomId}`)
$effect(() => {
  const rt = connectRealtime({ router, channels: [channel] })
  return () => rt.close()
})
```

React has the same trap with objects in the `useEffect` dependency list: depend on the id, not on the object.

### 18.4 Choosing a transport

| | SSE | WebSocket |
|---|---|---|
| Server | `hub.SSE()` | `hub.WebSocket()` |
| Client library | none (EventSource) | none |
| Join/leave channels | reconnects with the new list | in-band messages |
| Through proxies / corporate networks | best (plain HTTP) | usually fine |
| Connections per browser | 6 per host on HTTP/1.1 (use HTTP/2) | no limit |
| Recommended for | reload signals, dashboards, notifications | many channels per page, frequent events |

Both use the same hub, authorization and broker; you can mount both at once. For chat: SSE when a page shows one room, WebSocket when a page follows many rooms or switches between them. Messages are **sent** with a normal Inertia request in both cases; the WebSocket only accepts subscribe / unsubscribe.

### 18.5 WebSocket details

- **Origin check:** only same-origin browser connections are accepted (the `Origin` host must equal the request `Host`), blocking cross-site WebSocket hijacking. Behind a reverse proxy keep the `Host` header, or list your public origin in `OriginPatterns`. The check runs before `Authorize` and before a connection slot is taken.
- **Initial channels and caps** are checked before the upgrade: 403 refused channel, 429 `MaxConnectionsPerKey`, 503 `MaxConnections`. More channels can be joined later with messages; a connection with no channel after `JoinTimeout` is closed (1008).
- **Abuse limits:** client messages max 4 KB and 60 per 10 s; 10 refused subscribes close the connection (1008). `Authorize` therefore runs at most ~10 times per connection for refused channels.
- **Client → server** (max 4 KB per message; messages only manage subscriptions; send data to the server with normal Inertia requests, where CSRF and validation apply):
  `{"type":"subscribe","channel":"x"}`, `{"type":"unsubscribe","channel":"x"}`
- **Server → client:**
  `{"type":"event","channel":"x","event":"reload","reload":["users"]}`, `{"type":"event","channel":"x","event":"message","data":{...}}`,
  `{"type":"subscribed","channel":"x"}`, `{"type":"unsubscribed","channel":"x"}`, `{"type":"error","channel":"x","error":"forbidden"}`
- A client that falls behind is closed with status 1013 (try again later) and reconnects. Every write and ping has a `WriteTimeout`.
- Each event is JSON-encoded once and the same bytes are written to every connection.
- Works with Gin 1.10+ (the handler works around coder/websocket's Gin hijack incompatibility).

### 18.6 SSE details

- `GET /realtime/sse?channel=a&channel=b` (or `?channels=a,b`); 400 without channels or with an invalid name, 403 if `Authorize` refuses any channel or the `Origin` is foreign (same rule and `OriginPatterns` as WebSocket), 429 / 503 over the connection caps.
- A request without `Origin` that the browser marks as coming from another site (`Sec-Fetch-Site: cross-site` or `same-site`, e.g. `<img src="/realtime/sse?...">`) gets 403, so foreign pages can't use up a visitor's connections.
- Every write has a deadline (`WriteTimeout`): a client that stops reading is dropped within seconds instead of pinning a goroutine and socket buffers.
- Each event is encoded once (`data: {...}\n\n`) and the same bytes go to every stream.
- Each event is one message whose `data:` line is the JSON-encoded `Event` (`{"channel","event","data","reload"}`); `: ping` comments every `Heartbeat`.
- Headers: `Content-Type: text/event-stream`, `Cache-Control: no-cache, no-transform`, `X-Accel-Buffering: no`.
- Cross-origin pages cannot read the stream (no CORS headers are sent), so cookies cannot leak events to another site. Don't add a permissive CORS middleware with credentials to this route.

### 18.7 Multiple instances (Broker)

Without a broker, an event only reaches clients connected to the instance that published it. Implement `Broker` with your pub/sub system:

```go
type Broker interface {
	Publish(ctx context.Context, payload []byte) error                  // to every instance, including this one
	Subscribe(ctx context.Context, deliver func(payload []byte)) error  // block until ctx is done
}
```

With a broker, `Publish`/`Reload` encode the event and hand it to the broker; each instance's hub delivers what the broker brings back. If `Subscribe` returns an error, the hub retries with backoff (100ms → 10s) and reports it to `OnError`.

Example with Redis (`github.com/redis/go-redis/v9`; not shipped with ginertia):

```go
type RedisBroker struct {
	RDB     *redis.Client
	Channel string // e.g. "ginertia:realtime"
}

func (b RedisBroker) Publish(ctx context.Context, p []byte) error {
	return b.RDB.Publish(ctx, b.Channel, p).Err()
}

func (b RedisBroker) Subscribe(ctx context.Context, deliver func([]byte)) error {
	sub := b.RDB.Subscribe(ctx, b.Channel)
	defer sub.Close()
	if _, err := sub.Receive(ctx); err != nil { // wait for the subscription
		return err
	}
	ch := sub.Channel()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case m, ok := <-ch:
			if !ok {
				return errors.New("redis subscription closed")
			}
			deliver([]byte(m.Payload))
		}
	}
}

hub := realtime.New(realtime.Config{Authorize: authorize, Broker: RedisBroker{RDB: rdb, Channel: "ginertia:realtime"}})
```

### 18.8 Adapter interface (custom transports)

Both built-in transports are built on the public subscription API; use it to add your own (Socket.IO, gRPC streams, WebTransport, ...):

```go
sub, err := hub.Subscribe(r, "users")   // checks Authorize for each channel
defer sub.Close()
sub.Join("user.42")                      // re-checks Authorize with the same request
sub.Leave("users")
for {
	select {
	case ev := <-sub.Events():          // realtime.Event
		send(ev)
	case <-sub.Done():                  // closed: hub shutdown or client too slow (sub.Err())
		return
	}
}
```

`ev.Data` is the value passed to `Publish` itself, not a copy (with a broker: the decoded JSON). Encode it right away, or don't change it after publishing.

`hub.Stats()` returns open connections and subscribers per channel (useful for metrics).

### 18.9 Deployment

- Go's `http.Server` `WriteTimeout` applies to streams: leave it at 0 (the default with `r.Run`); the handlers set their own per-write deadlines.
- Connection caps: set `ConnectionKey` to the session's user ID (or IP) and keep `MaxConnections` below what your memory allows (§18.10). With nginx, `limit_conn` per IP is a good extra layer.
- Nginx:

  ```nginx
  location /realtime/ {
      proxy_pass http://127.0.0.1:8080;
      proxy_http_version 1.1;
      proxy_set_header Host $host;                 # WebSocket origin check
      proxy_set_header Upgrade $http_upgrade;      # WebSocket
      proxy_set_header Connection $connection_upgrade;
      proxy_buffering off;                         # SSE (also sent as X-Accel-Buffering: no)
      proxy_read_timeout 1h;
  }
  ```

  with `map $http_upgrade $connection_upgrade { default upgrade; '' close; }` in the `http` block.
- Disable response compression middleware on SSE routes (it buffers the stream).
- Serve over HTTP/2 if pages use SSE: HTTP/1.1 browsers allow only 6 connections per host, shared by all tabs.
- Several instances: add a `Broker`. No sticky sessions are needed.

### 18.10 Capacity and performance

Measured with `_bench/realtime` (server pinned to 1 core of a 2 vCPU VM, load client on the other core; every connection subscribed to a shared channel and a per-user channel; 200-byte payload; all events delivered, 0 failures, goroutines back to baseline after disconnect):

| Connections | Transport | RSS idle | RAM per connection | CPU @ 10 events/s | CPU @ 100 events/s | Fan-out latency p50 / p99 @ 10/s |
|---|---|---|---|---|---|---|
| 200 | SSE | 19 MB | ~35 KB | 3% of 1 core | — | 2 / 9 ms |
| 200 | WebSocket | 22 MB | ~51 KB | 4% | — | 2 / 9 ms |
| 500 | SSE | 29 MB | ~34 KB | 6% | 40% | 4 / 13 ms |
| 500 | WebSocket | 36 MB | ~49 KB | 8% | 50% | 6 / 20 ms |
| 2000 | SSE | 77 MB | ~33 KB | 25% | — | 17 / 36 ms |
| 2000 | WebSocket | 104 MB | ~47 KB | 31% | — | 21 / 72 ms |

"Events/s" are broadcasts to every connection (500 connections × 100/s = 50,000 messages/s). Idle connections cost no CPU (one heartbeat every 25 s). Rules of thumb:

- RAM ≈ 12 MB + 35 KB × SSE connections (50 KB for WebSocket): 500 users fit in under 40 MB.
- CPU scales with messages delivered (connections × events/s), not with connections. Prefer one `Reload` signal per change over streaming every row.
- Each connection holds 2 goroutines and one file descriptor: raise `ulimit -n` above your peak connections.
- The real cost of `Reload` is the partial reloads it triggers (one HTTP request per open page). Group changes (the client merges events within 50 ms) and avoid publishing on hot loops.

Chat workload, measured with `_bench/chat`: each message is a `POST` that publishes to its room, and latency runs from the start of the POST to arrival at each member. Server on 1 core (2.1 GHz), client on another core of the same machine, so add your network latency. No message was lost in these runs.

| Scenario | SSE p50 / p99 | WebSocket p50 / p99 | CPU SSE / WebSocket |
|---|---|---|---|
| 500 rooms × 2 users, 500 msg/s | 0.28 / 0.47 ms | 0.30 / 0.53 ms | 9% / 10% |
| 50 rooms × 20 users, 200 msg/s | 0.48 / 0.85 ms | 0.52 / 1.2 ms | 10% / 12% |
| 10 rooms × 100 users, 100 msg/s | 1.1 / 2.6 ms | 1.2 / 3.3 ms | 15% / 18% |
| 1 room × 1000 users, 20 msg/s | 8 / 17 ms | 10 / 29 ms | 26% / 32% |
| 250 rooms × 20 users, 200 msg/s | 0.47 / 0.84 ms | 0.54 / 0.94 ms | 10% / 12% |

With rooms of 20, one core delivered 40,000 messages/s at p99 14–21 ms and 80,000/s at p99 100–120 ms. At 120,000/s WebSocket clients started to fall behind and were disconnected.

### 18.11 Security notes

- `Authorize` runs when a channel is joined, and again every `ReauthorizeInterval` if set. Navigating away from the page (or logout, which redirects) closes the connection. To cut off a user immediately (ban, password change, logout on all devices), call `hub.Disconnect(match)`; events still queued for that client are not sent, the client reconnects and `Authorize` refuses it (if it looks access up, see §18.1). `match` runs while the hub is locked: keep it fast and don't call the hub from it. Avoid secrets in event payloads: prefer `Reload`, which refetches through your handlers.
- Never trust the channel name for anything but routing: it comes from the client.
- Defaults are fail-closed: `New` requires `Authorize`; invalid names are rejected; SSE and WebSocket refuse foreign `Origin`s; at most `MaxChannels` per connection and `MaxConnections` per instance; WebSockets must join a channel within `JoinTimeout`; client messages are capped (4 KB, 60 per 10 s, 10 refused subscribes); every write has a deadline; slow clients are dropped instead of buffering without limit.
- **Anonymous connections count too.** A WebSocket takes a slot before it joins a channel, so visitors who never pass `Authorize` can fill `MaxConnections` and lock everyone out. Put the realtime routes behind your auth middleware so guests are refused before the upgrade, or set `ConnectionKey` with an IP fallback.
- Denial-of-service checklist: set `ConnectionKey` (user ID) so one account cannot open thousands of streams; keep `Authorize` cheap (it runs per join); put a per-IP `limit_conn` in front for anonymous floods.
- `security`-style regression tests live in `realtime/attack_test.go` (stalled readers, idle sockets, subscribe floods, connection caps, cross-origin SSE, revoked access) and `realtime/review_test.go` (panicking `Authorize`, recycled contexts, payload snapshots, foreign pages).

### 18.12 Tests

```bash
go test -race ./realtime/...
# load benchmark (server and client pinned to separate cores):
go build -o /tmp/rtsrv ./_bench/realtime/server && go build -o /tmp/rtload ./_bench/realtime/load
python3 _bench/realtime/run.py /tmp/rtsrv /tmp/rtload 200 500 2000
# chat benchmark (Linux):
go build -o /tmp/chatsrv ./_bench/chat/server && go build -o /tmp/chatload ./_bench/chat/load
python3 _bench/chat/run.py '[["/tmp/chatsrv","sse",50,20,200,10],["/tmp/chatsrv","ws",50,20,200,10]]'

# Browser end-to-end with the example app (Playwright):
cd example && npm run build && go build -o app .
python3 e2e/realtime.py sse
python3 e2e/realtime.py websocket
```

---

## 19. Wire protocol reference

### Request headers read by ginertia

| Header | Meaning |
|---|---|
| `X-Inertia: true` | Inertia visit → JSON response |
| `X-Inertia-Version` | client asset version; mismatch on GET → 409 |
| `X-Inertia-Partial-Component` | component for a partial reload; must equal the rendered component |
| `X-Inertia-Partial-Data` | comma-separated `only` keys (top-level only) |
| `X-Inertia-Partial-Except` | comma-separated `except` keys |
| `X-Inertia-Reset` | comma-separated keys whose merge metadata is dropped (client replaces instead of merging) |
| `X-Inertia-Except-Once-Props` | once-prop keys the client already holds |
| `X-Inertia-Error-Bag` | nests `WithErrors` output under this bag name |
| `X-Inertia-Infinite-Scroll-Merge-Intent` | `prepend` → scroll items go to `prependProps`; otherwise `mergeProps` |
| `Purpose: prefetch` | do not consume flash data |
| `Upgrade: websocket` / `Accept: text/event-stream` | stream request (`IsStream`): do not consume flash data |
| `Referer` | used by `Back` |
| `X-XSRF-TOKEN` / form `_token` | CSRF token (CSRF middleware) |

### Response headers / status codes

| Situation | Status | Headers |
|---|---|---|
| Inertia render | 200 | `X-Inertia: true`, `Vary: X-Inertia`, `Content-Type: application/json; charset=utf-8` |
| HTML render | 200 | `Vary: X-Inertia`, `Content-Type: text/html; charset=utf-8` |
| `Redirect` on GET | 302 | `Location` |
| `Redirect`/`Back` on non-GET, or 302 after PUT/PATCH/DELETE (Inertia) | 303 | `Location` |
| Asset version mismatch | 409 | `X-Inertia-Location: <relative request URI>` |
| `Location()` on Inertia request | 409 | `X-Inertia-Location: <target>` |
| `Location()` on normal request | 302 | `Location` |
| CSRF failure | 419 | — |
| Resolver/marshal/template error, unsafe `Location` | 500 | empty body |

### HTML payload

```html
<script data-page="app" type="application/json">{…page JSON…}</script><div id="app"></div>
```

Every `<` in the JSON is replaced with `\u003c` before embedding, regardless of `Config.Marshal`, so prop content can never close the script element. This is regression-tested and fuzzed with both `encoding/json` and an encoder that does not escape HTML.

### Exported header constants

```go
HeaderInertia          = "X-Inertia"
HeaderVersion          = "X-Inertia-Version"
HeaderLocation         = "X-Inertia-Location"
HeaderRedirect         = "X-Inertia-Redirect"
HeaderPartialComponent = "X-Inertia-Partial-Component"
HeaderPartialData      = "X-Inertia-Partial-Data"
HeaderPartialExcept    = "X-Inertia-Partial-Except"
HeaderErrorBag         = "X-Inertia-Error-Bag"
HeaderReset            = "X-Inertia-Reset"
HeaderExceptOnceProps  = "X-Inertia-Except-Once-Props"
HeaderMergeIntent      = "X-Inertia-Infinite-Scroll-Merge-Intent"
```

---

## 20. Recipes

### 20.1 Authentication

```go
// Share the current user with every page (register after inertia.Middleware()).
func shareUser(c *gin.Context) {
	if u, ok := currentUser(c); ok {
		ginertia.Share(c, "auth", gin.H{"user": gin.H{"id": u.ID, "name": u.Name}}) // DTO, not the DB model
	} else {
		ginertia.Share(c, "auth", gin.H{"user": nil})
	}
	c.Next()
}

// Protect a route group.
func requireAuth(c *gin.Context) {
	if _, ok := currentUser(c); !ok {
		ginertia.Redirect(c, "/login") // works for full loads and Inertia visits
		return
	}
	ginertia.EncryptHistory(c, true)
	c.Next()
}

app := r.Group("/", requireAuth)
app.GET("/", home)
app.POST("/logout", logout) // calls ginertia.ClearHistory(c) then Redirect("/login")
```

```svelte
<!-- Layout.svelte -->
<script>
  import { Link, page } from '@inertiajs/svelte'
</script>
{#if page.props.auth.user}
  <span>{page.props.auth.user.name}</span>
  <Link href="/logout" method="post" as="button">Log out</Link>
{/if}
```

### 20.2 "Load more" with `Merge`

```go
users, hasMore := store.Page(page, 8)
ginertia.Render(c, "Users/Index", gin.H{
	"users":   ginertia.Merge(users).MatchOn("id"),
	"page":    page,
	"hasMore": hasMore,
})
```

```js
router.reload({ data: { page: page + 1 }, only: ['users', 'page', 'hasMore'] })
```

### 20.3 Infinite scroll

```go
const perPage = 15
page := max(atoi(c.DefaultQuery("page", "1")), 1)
posts := repo.Posts(offset(page, perPage), perPage+1) // one extra row
hasMore := len(posts) > perPage
if hasMore { posts = posts[:perPage] }

ginertia.Render(c, "Feed", gin.H{
	"posts": ginertia.ScrollPage(posts, page, hasMore).MatchOn("id"),
})
```

```svelte
<script>
  import { InfiniteScroll } from '@inertiajs/svelte'
  let { posts } = $props()
</script>
<InfiniteScroll data="posts" buffer={200}>
  {#each posts.data as post (post.id)}<article>{post.title}</article>{/each}
  {#snippet loading()}Loading…{/snippet}
</InfiniteScroll>
```

Cursor pagination:

```go
ginertia.Scroll(gin.H{"data": items}, ginertia.ScrollMeta{
	PageName:    "cursor",
	CurrentPage: cursor,
	NextPage:    nextCursor, // nil when done
})
```

### 20.4 Deferred props

```go
ginertia.Render(c, "Dashboard", gin.H{
	"summary": summary,
	"stats":   ginertia.Defer(func() any { return slowStats() }),             // group "default"
	"chart":   ginertia.Defer(func() any { return slowChart() }, "charts"),   // separate request
})
```

```svelte
<script>
  import { Deferred } from '@inertiajs/svelte'
  let { stats } = $props()
</script>
<Deferred data="stats">
  {#snippet fallback()}<div class="skeleton"></div>{/snippet}
  <b>{stats.total}</b>
</Deferred>
```

### 20.5 Partial reloads and polling

```go
ginertia.Render(c, "Home", gin.H{
	"serverTime": func() string { return time.Now().Format("15:04:05") }, // only runs when requested
	"heavy":      ginertia.Optional(func() any { return expensive() }),   // never on first load
})
```

```js
router.reload({ only: ['serverTime'] })
const poll = usePoll(2000, { only: ['serverTime'] })
```

### 20.6 Once props

```go
"countries": ginertia.Once(func() any { return repo.Countries() }).Until(24 * time.Hour),
```

The client keeps the value across visits and tells the server via `X-Inertia-Except-Once-Props`; the resolver is skipped until it expires or is explicitly requested with `only`.

### 20.7 External redirect / OAuth

```go
r.GET("/auth/github", func(c *gin.Context) {
	ginertia.Location(c, oauthCfg.AuthCodeURL(state))
})
```

### 20.8 Custom JSON encoder

```go
import "github.com/bytedance/sonic"

ginertia.Config{Marshal: sonic.Marshal}
```

HTML payload safety does not depend on the encoder: ginertia replaces every `<` with `\u003c` before embedding the JSON in the `<script>` tag, so encoders that don't escape HTML (such as `sonic.Marshal`) are safe.

### 20.9 Custom error handler

```go
ginertia.Config{
	ErrorHandler: func(c *gin.Context, err error) {
		slog.Error("inertia render", "err", err, "path", c.Request.URL.Path)
		c.AbortWithStatus(http.StatusInternalServerError)
	},
}
```

Don't write `err.Error()` to the response body; it may contain internal details.

### 20.10 Per-page `<title>` without SSR

Either use `<svelte:head><title>…</title></svelte:head>` in components (updates on client navigation), or `ViewData(c, "title", …)` (first load only). Using both is fine.

### 20.11 Realtime chat

One room per page. Three rules make it reliable: **save, then publish**; **deduplicate by id**; **reload the messages on every (re)connect**. `currentUser` is your own session lookup, as in §20.1.

```go
// Message is the DTO sent both as a prop and over realtime.
type Message struct {
	ID        int64     `json:"id"`
	From      string    `json:"from"`
	Text      string    `json:"text"`
	CreatedAt time.Time `json:"createdAt"`
}

type ChatStore interface {
	IsMember(roomID, userID int64) bool
	Latest(roomID int64, limit int) ([]Message, error) // oldest first
	Save(roomID, userID int64, text string) (Message, error)
}

type chat struct {
	store ChatStore
	hub   *realtime.Hub
}

func roomChannel(id int64) string { return "room." + strconv.FormatInt(id, 10) }

func newChatHub(store ChatStore) *realtime.Hub {
	return realtime.New(realtime.Config{
		Authorize: func(r *http.Request, channel string) bool {
			c, ok := realtime.GinContext(r)
			if !ok {
				return false
			}
			user, ok := currentUser(c)
			if !ok {
				return false
			}
			id, found := strings.CutPrefix(channel, "room.")
			roomID, err := strconv.ParseInt(id, 10, 64)
			return found && err == nil && store.IsMember(roomID, user.ID) // asks the database every time
		},
		ReauthorizeInterval: time.Minute, // removed members lose the stream within a minute
		ConnectionKey: func(r *http.Request) string {
			c, ok := realtime.GinContext(r)
			if !ok {
				return r.RemoteAddr
			}
			if user, ok := currentUser(c); ok {
				return "user:" + strconv.FormatInt(user.ID, 10)
			}
			return "ip:" + c.ClientIP()
		},
	})
}

func (h *chat) room(c *gin.Context) (int64, bool) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	user, ok := currentUser(c)
	if err != nil || !ok || !h.store.IsMember(id, user.ID) {
		c.AbortWithStatus(http.StatusNotFound)
		return 0, false
	}
	return id, true
}

// GET /rooms/:id
func (h *chat) show(c *gin.Context) {
	id, ok := h.room(c)
	if !ok {
		return
	}
	ginertia.Render(c, "Chat/Room", gin.H{
		"roomId":   id,
		"messages": func() (any, error) { return h.store.Latest(id, 50) },
	})
}

type messageInput struct {
	Text string `json:"text" form:"text" binding:"required,max=2000"`
}

// POST /rooms/:id/messages
func (h *chat) send(c *gin.Context) {
	id, ok := h.room(c)
	if !ok {
		return
	}
	var in messageInput
	if err := c.ShouldBind(&in); err != nil {
		ginertia.WithErrors(c, ginertia.ValidationErrors(err, &in))
		ginertia.Back(c)
		return
	}
	user, _ := currentUser(c)
	msg, err := h.store.Save(id, user.ID, in.Text) // 1. save
	if err != nil {
		c.AbortWithStatus(http.StatusInternalServerError)
		return
	}
	_ = h.hub.Publish(roomChannel(id), "message", msg) // 2. then publish
	ginertia.Back(c)
}
```

```go
// after ginertia.CSRF(...), inertia.Middleware() and your session middleware
hub := newChatHub(store)
defer hub.Close()
h := &chat{store: store, hub: hub}

app := r.Group("/", requireAuth) // guests never reach the realtime routes
app.GET("/realtime/sse", hub.SSE())
app.GET("/realtime/ws", hub.WebSocket())
app.GET("/rooms/:id", h.show)
app.POST("/rooms/:id/messages", h.send)
```

```svelte
<!-- Pages/Chat/Room.svelte -->
<script>
  import { router, useForm } from '@inertiajs/svelte'
  import { connectRealtime } from '../../lib/ginertia-realtime.js'

  let { roomId, messages, errors } = $props()

  let live = $state([]) // received over the stream
  // Union of both sources by id: a message can arrive through either or both.
  const all = $derived(
    [...new Map([...messages, ...live].map((m) => [m.id, m])).values()].sort((a, b) => a.id - b.id),
  )

  // $derived keeps the effect from re-running on every reload: props are
  // replaced each time, but this only changes when its value does.
  const channel = $derived(`room.${roomId}`)

  $effect(() => {
    const name = channel
    live = []
    const rt = connectRealtime({
      channels: [name],
      transport: 'sse',
      // Every (re)connect: fetch what was sent while no stream was open,
      // including between the page render and the first connect.
      onStatus: (s) => s === 'open' && router.reload({ only: ['messages'] }),
    })
    rt.on('message', (ev) => live.push(ev.data))
    return () => rt.close()
  })

  const form = useForm({ text: '' })
  function send(e) {
    e.preventDefault()
    form.post(`/rooms/${roomId}/messages`, {
      only: ['messages', 'errors'],
      preserveScroll: true,
      onSuccess: () => form.reset(),
    })
  }
</script>

<ul>
  {#each all as m (m.id)}
    <li><b>{m.from}</b> {m.text}</li>
  {/each}
</ul>
<form onsubmit={send}>
  <input bind:value={form.text} maxlength="2000" autocomplete="off" />
  <button disabled={form.processing}>Send</button>
  {#if errors?.text}<p>{errors.text}</p>{/if}
</form>
```

- **WebSocket instead of SSE:** set `transport: 'websocket'` and ``url: `/realtime/ws?channel=${name}` ``. With the channel in the URL the server joins it before the connection opens, so the reload in `onStatus` can't run ahead of the subscription.
- **Many rooms on one page** (sidebar with unread counts): use one WebSocket connection with `rt.join(...)` / `rt.leave(...)` and check `ev.channel` in the listener. Raise `MaxChannels` (default 32) if needed.
- **Longer absences:** the reload returns the latest 50 messages. If more can be missed, load older ones by id (§20.3) or accept `?after=<last id>`.
- **Removing a member:** update the database, then `hub.Disconnect(match)` to cut the stream at once.
- **Limits:** cap the message length (as above) and rate-limit the POST route; every message is multiplied by the size of the room.

---

## 21. Testing your handlers

```go
func TestUsersIndex(t *testing.T) {
	gin.SetMode(gin.TestMode)
	e := ginertia.MustNew(ginertia.Config{
		RootView: "app.html",
		RootFS:   fstest.MapFS{"app.html": {Data: []byte(`<html><head>{{ .inertiaHead }}</head><body>{{ .inertia }}</body></html>`)}},
		Version:  "test",
	})
	r := gin.New()
	r.Use(e.Middleware())
	r.GET("/users", usersIndex)

	req := httptest.NewRequest("GET", "/users", nil)
	req.Header.Set(ginertia.HeaderInertia, "true")
	req.Header.Set(ginertia.HeaderVersion, "test") // must match, or you get 409
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)

	var page ginertia.Page
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if page.Component != "Users/Index" { t.Fatalf("component %q", page.Component) }
}
```

Tips:
- Set a fixed `Version` so the version header can match.
- Partial reload: add `X-Inertia-Partial-Component` and `X-Inertia-Partial-Data`.
- To test errors/flash across a redirect, copy the `Set-Cookie` from the first response into the second request.
- `Engine.BuildPage` can be called directly inside a handler under test to inspect the page without HTTP.

Library tests:

```bash
go test -race ./...
go test -run=^$ -fuzz=FuzzPageScript -fuzztime=60s .
go test -run=^$ -fuzz=FuzzFlashCookie -fuzztime=60s .
```

Browser end-to-end security checks (Playwright, against the example app built with `npm run build` and started with `APP_ENV=production APP_KEY=x ./app`):

```bash
python3 example/e2e/xss.py CSR      # XSS payloads through props (run again with SSR=1 and the SSR server)
python3 example/e2e/csrf.py         # CSRF from a sibling subdomain with a planted signed token
python3 example/e2e/e2e_all.py      # full feature run
```

---

## 22. Production deployment

1. `npm run build` **before** `go build` (embedding `public/` requires the build output to exist).
2. `go build` with `//go:embed views all:public` and `RootFS`/`Vite.FS` pointing at the embed FS. The `all:` prefix is required so `public/build/.vite/manifest.json` (a dot-directory) is embedded.
3. Set `Vite.DisableDev: true` so a stale or planted `public/hot` can never switch the site to a dev server URL.
4. Set `APP_KEY` (or your equivalent) to the same random secret on every instance; use it for `CookieFlashStore.Secret` and `CSRFConfig.Secret`.
5. Serve over HTTPS (cookies get `Secure` automatically on TLS; behind a TLS-terminating proxy, set `Secure: true` explicitly on both `CSRFConfig` and `CookieFlashStore`).
6. Deploy all instances with the same build. Mixed builds behind a load balancer produce different versions → repeated 409 full reloads.
7. Optional SSR: run `node bootstrap/ssr/ssr.js` as a sidecar/service and set `Config.SSR`.
8. Set `ReloadRootView: false` and `gin.SetMode(gin.ReleaseMode)`.

Performance reference (from `_bench/`, 2 vCPU VM, mixed traffic): ~9,500 req/s, p99 ~22 ms; post-GC heap flat over 1.7M requests; 0 data races under `-race`.

---

## 23. Security model

Handled by the library (regression tests in `security_test.go`):

| Risk | Mitigation |
|---|---|
| XSS through props in the HTML payload | every `<` escaped as `\u003c` regardless of `Config.Marshal`; fuzz-tested with an HTML-escaping and a non-escaping encoder |
| Open redirect via `Referer` in `Back` | same-host or path-only referers, reduced to path; `//` and `/\` rejected |
| Host header injection on 409 | `X-Inertia-Location` is a relative URI |
| Protocol-relative URL from a `//evil.example` request path | leading slashes are collapsed in the 409 `X-Inertia-Location` and in `page.url` |
| CSRF, including from sibling subdomains (cookie tossing) | `CSRF` middleware: `Sec-Fetch-Site` / `Origin` check plus HMAC-signed double-submit token; 419 on failure |
| Forged flash/errors | HMAC-signed cookie; random key if `Secret` unset |
| Replayed / tossed flash cookie | signed issue time, rejected after `CookieFlashStore.MaxAge` (default 5 min) |
| Scripts loaded from a stale/planted `public/hot` | `Vite.DisableDev` ignores the hot file and `DevURL` |
| `javascript:` URLs in `Location` | only empty/`http`/`https` schemes allowed |
| Internal error leakage | parser errors replaced by a generic message; resolver errors → empty 500 |
| Clobbering `Vary` set by other middleware | `Vary` is appended |

Your responsibility:

- **All props reach the browser.** Use DTOs or `json:"-"` for sensitive fields.
- `Optional`/`Defer`/`Once` are delivery mechanisms, not authorization.
- Authorize every handler, including those only reached via partial reloads.
- Use a strong, shared secret; HTTPS in production (`Secure: true` behind a TLS proxy).
- Never pass user input to `Location`/`Redirect` without `IsLocalURL` (or an allowlist).
- Set `Vite.DisableDev: true` in production.
- Limit request body size in front of `CSRF` where large uploads are not expected.
- On logout: `ClearHistory(c)` server side and `router.flushAll()` client side.

---

## 24. Limitations

- **Precognition** (live validation while typing) is not implemented.
- **Dot notation in `only` / `except`** (`only: ['users.data']`) is not supported; only top-level prop keys are matched.
- The Vite plugin is a file to copy, not an npm package.
- The asset version (manifest md5) and the manifest itself are cached for the process lifetime.
- `CookieFlashStore` is limited to ~4 KB of encoded data.

---

## 25. Troubleshooting

| Symptom | Cause / fix |
|---|---|
| panic `Middleware() is not registered on this route` | `r.Use(inertia.Middleware())` missing or registered after the route/group |
| `vite manifest not found` | run `npm run build`, or start `npm run dev`; check `ManifestPath`/`FS` |
| `"x" is not in the vite manifest` | entry passed to `{{ vite }}` must match `input` in the Vite plugin exactly |
| Assets 404 in production | missing `r.StaticFS("/build", …)` or `BaseURL` mismatch |
| No HMR in dev | Vite not running, or Go not started from the directory containing `public/hot` |
| Production serving dev-server URLs | stale `public/hot` next to the binary; delete it |
| SSE events arrive in bursts or late | a proxy or compression middleware buffers the stream: `proxy_buffering off` in nginx, no gzip on the SSE route (§18.9) |
| WebSocket handshake gets 403 behind a proxy | the proxy rewrites `Host`, so the browser's `Origin` no longer matches: keep `Host`, or set `realtime.Config.OriginPatterns` |
| Realtime events never reach other users with several instances | no `Broker` configured: each instance only knows its own connections (§18.7) |
| The stream reopens and the page reloads in a loop | the `$effect` / `useEffect` that calls `connectRealtime` reads a prop directly: go through `$derived` or a primitive id (§18.3) |
| Messages missing after a reconnect | the hub stores nothing: save before publishing and reload the prop when the status becomes `open` (§20.11) |
| Every subscribe is refused with `forbidden` | `Authorize` returned false or panicked: set `Config.OnError` to see panics; check that session middleware runs before the realtime routes |
| Logged-in users get 503 on realtime routes | `MaxConnections` is used up, often by anonymous sockets: set `ConnectionKey` and put the routes behind auth (§18.11) |
| `router.reload` from realtime appends duplicates to a list | the prop is a `ginertia.Merge` prop: pass `reloadOptions: { reset: ['thatProp'] }` to `connectRealtime` |
| Every navigation does a full reload | version mismatch: different builds across instances, or a changing `VersionFunc` |
| Flash/errors lost after redirect | `Secret` differs across instances or is unset with multiple instances; data > 4 KB; or the redirect target loaded later than `CookieFlashStore.MaxAge` (server clocks out of sync?) |
| Production page loads scripts from `localhost:5173` | stale `public/hot`; set `Vite.DisableDev: true` |
| `419` on every POST | `CSRFConfig.Secret` differs across instances, or a non-Inertia client is not sending `X-XSRF-TOKEN`/`_token` |
| `419` only in production behind a proxy | the proxy rewrites `Host`, so the browser's `Origin` no longer matches; preserve `Host` in the proxy or add the public origin to `CSRFConfig.TrustedOrigins` |
| `419` from a separate frontend domain | add that origin to `CSRFConfig.TrustedOrigins` |
| Props missing after `router.reload({ only })` | prop key not in `only`, or nested key used (`a.b`); use top-level keys |
| Partial reload returns all props | component name in `Render` differs from the page's current component |
| Resolver func causes 500 | signature not supported (see §8.1) or it returned an error; check `c.Errors` / `ErrorHandler` |
| Validation error keys don't match form fields | add `json`/`form` tags matching the client form keys |
| `errors` key `"_"` | request body could not be parsed (wrong `Content-Type`, malformed JSON) |
| Back button shows private page after logout | add `router.flushAll()` on `clearHistory` and call `ClearHistory(c)` |

---

## 26. Complete exported API

```go
// Engine
type Config struct{ … }                       // §5
type Engine struct{ … }
func New(cfg Config) (*Engine, error)
func MustNew(cfg Config) *Engine
func (e *Engine) Middleware() gin.HandlerFunc
func (e *Engine) Share(key string, value any)
func (e *Engine) Version() string
func (e *Engine) Render(c *gin.Context, component string, props map[string]any)
func (e *Engine) BuildPage(c *gin.Context, component string, props map[string]any) (*Page, error)

// Request helpers
func IsInertia(c *gin.Context) bool
func IsStream(c *gin.Context) bool
func Render(c *gin.Context, component string, props map[string]any)
func Share(c *gin.Context, key string, value any)
func ViewData(c *gin.Context, key string, value any)
func EncryptHistory(c *gin.Context, encrypt bool)
func ClearHistory(c *gin.Context)

// Redirects
func Redirect(c *gin.Context, location string)
func Back(c *gin.Context, fallback ...string)
func Location(c *gin.Context, target string)

// Errors & flash
func WithErrors[V any](c *gin.Context, errs map[string]V)
func Flash(c *gin.Context, key string, value any)
func ValidationErrors(err error, obj any, msg ...MessageFunc) map[string]string
type MessageFunc func(fe validator.FieldError, field string) string
var DefaultMessage MessageFunc

// Props
type Props = map[string]any
func Optional(resolver any) OptionalProp
func Lazy(resolver any) OptionalProp
func Always(value any) AlwaysProp
func Defer(resolver any, group ...string) DeferProp
func (DeferProp) Merge() DeferProp
func (DeferProp) DeepMerge() DeferProp
func Merge(value any) MergeProp
func DeepMerge(value any) MergeProp
func (MergeProp) Prepend() MergeProp
func (MergeProp) MatchOn(fields ...string) MergeProp
func Once(resolver any) OnceProp
func (OnceProp) Until(ttl time.Duration) OnceProp
func Scroll(value any, meta ScrollMeta) ScrollProp
func ScrollPage(items any, page int, hasMore bool) ScrollProp
func (ScrollProp) Wrapper(key string) ScrollProp
func (ScrollProp) PageName(name string) ScrollProp
func (ScrollProp) MatchOn(fields ...string) ScrollProp
type ScrollMeta struct{ PageName string; PreviousPage, NextPage, CurrentPage any }

// Page object
type Page struct{ … }                         // §7
type OnceMeta struct{ Prop string; ExpiresAt *int64 }
type ScrollMetaOut struct{ ScrollMeta; Reset bool }

// Vite / SSR
type Vite struct{ DisableDev bool; HotFile, DevURL, BaseURL, ManifestPath string; FS fs.FS }
func (*Vite) IsDev() bool
func (*Vite) Tags(entries ...string) (template.HTML, error)
func (*Vite) Asset(path string) (string, error)
type SSR struct{ URL string; Timeout time.Duration; Client *http.Client; OnError func(*gin.Context, error) }

// Flash storage
type FlashData struct{ Errors, Flash map[string]any; ClearHistory bool }
type FlashStore interface {
	Read(c *gin.Context) (*FlashData, error)
	Write(c *gin.Context, data *FlashData) error
}
type CookieFlashStore struct{ Name string; Secret []byte; Path, Domain string; Secure bool; MaxAge time.Duration }

// CSRF
type CSRFConfig struct{ … }                   // §16
func CSRF(cfg CSRFConfig) gin.HandlerFunc

// Header constants: §19
```

Package `github.com/java1001/ginertia/realtime` (§18):

```go
func New(cfg Config) *Hub
type Config struct{ Authorize func(r *http.Request, channel string) bool; Broker Broker; BufferSize, MaxChannels int; Heartbeat, WriteTimeout time.Duration; OriginPatterns []string; OnError func(error); MaxConnections int; ConnectionKey func(*http.Request) string; MaxConnectionsPerKey int; JoinTimeout, ReauthorizeInterval time.Duration }
func (*Hub) SSE() gin.HandlerFunc
func (*Hub) WebSocket() gin.HandlerFunc
func (*Hub) Reload(channel string, props ...string) error
func (*Hub) Publish(channel, name string, data any) error
func (*Hub) Send(ev Event) error
func (*Hub) Subscribe(r *http.Request, channels ...string) (*Subscription, error)
func (*Hub) Stats() Stats
func (*Hub) Disconnect(match func(r *http.Request) bool) int
func (*Hub) Close() error
type Event struct{ Channel, Name string; Data any; Reload []string }   // JSON: channel, event, data, reload
type Subscription struct{ … }  // Join(ch) error, Leave(ch), Channels(), Reauthorize() []string, Events() <-chan Event, Done() <-chan struct{}, Err(), Request(), Close()
type Broker interface{ Publish(ctx, []byte) error; Subscribe(ctx, func([]byte)) error }
type Stats struct{ Connections int; Channels map[string]int }
func GinContext(r *http.Request) (*gin.Context, bool)   // a copy: read only
func ValidChannel(name string) bool
const ReloadEvent = "reload"
var ErrForbidden, ErrInvalidChannel, ErrTooManyChannels, ErrClosed, ErrServerFull, ErrTooManyConnections, ErrRevoked error
```

---

## 27. Integration checklist

Use this list when adding ginertia to an existing Gin app (or when an AI agent scaffolds one):

- [ ] `go get` the module; install Vite, the framework plugin and the matching `@inertiajs/*` client.
- [ ] Copy `vite-plugin-ginertia.js`; configure `input` (and `ssr` if used).
- [ ] Create `views/app.html` with `{{ vite "<entry>" }}`, `{{ .inertiaHead }}` and `{{ .inertia }}`.
- [ ] Create the client entry with a `resolve` that maps `"Dir/Name"` → `./Pages/Dir/Name.<ext>`.
- [ ] Create `ginertia.MustNew(Config{RootView, RootFS, Vite, Flash: &CookieFlashStore{Secret}})`.
- [ ] Serve `public/build` at `/build`.
- [ ] Register `ginertia.CSRF(...)` then `inertia.Middleware()` before routes.
- [ ] Share global props with `Engine.Share`; per-request props (auth user) via middleware calling `ginertia.Share(c, …)`.
- [ ] In handlers: `Render` for pages; `WithErrors` + `Back` on validation failure; `Flash` + `Redirect` on success.
- [ ] Add `json` + `form` tags to input structs so error keys match client form keys.
- [ ] Map DB models to DTOs before passing them as props.
- [ ] Logout: `ClearHistory(c)` + client `router.flushAll()` on `clearHistory`.
- [ ] Optional realtime: `realtime.New` with an `Authorize` that looks access up, a `ConnectionKey` and `OnError`; mount `hub.SSE()` / `hub.WebSocket()` behind auth middleware; save, then `hub.Reload(...)` / `hub.Publish(...)`; `connectRealtime(...)` in pages with cleanup on unmount, a `Broker` when running several instances.
- [ ] Production: build assets before `go build`, embed `all:public`, shared secret, HTTPS, same build on every instance.
- [ ] Production: `Vite{DisableDev: true}`, `Secure: true` on `CSRFConfig` + `CookieFlashStore` behind a TLS proxy, body size limit before `CSRF`.
- [ ] Redirects to user-supplied URLs go through `IsLocalURL`.
