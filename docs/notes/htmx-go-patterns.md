# htmx + Go patterns (after alexedwards.net/blog/how-i-use-htmx-with-go)

> Source article was 403-blocked at capture time (2026-07-17); patterns written
> from prior knowledge of it — whoever builds `internal/ui` should re-fetch and
> reconcile before coding.

1. **Progressive enhancement first.** Every page works as plain HTML (real URLs,
   full renders); htmx upgrades it. `hx-boost` on nav/forms; deep links and
   refresh always work.
2. **One decision point for full vs partial render:** check the `HX-Request: true`
   header in a small helper — full layout for normal requests, fragment-only for
   htmx requests. Never fork handler logic beyond that.
3. **Template organization:** `base.tmpl` layout + `pages/*.tmpl` + `partials/*.tmpl`;
   parse a template *set per page* (base+page+partials) at startup, embed via
   go:embed. Partials are the units htmx swaps.
4. **Handlers stay REST-shaped.** htmx talks to the same routes as the API where
   possible; response varies by `Accept`/`HX-Request`, not by duplicated routes.
5. **Useful response headers:** `HX-Push-Url` (history), `HX-Retarget`/`HX-Reswap`
   (redirect a fragment, e.g. render a form's errors elsewhere), `HX-Trigger`
   (fire client events, e.g. toast notifications). Validation failures re-render
   the form partial with 422.
6. **Live updates:** htmx SSE extension subscribed to our `/events` stream —
   host state changes patch table rows in place. No websockets, no JS framework.
