# Registry contract fixtures

These are recorded responses from the production registry
(`https://registry.devex.sh`) on 2026-11-11:

- `applications.json`: `GET /api/v1/applications?limit=2&page=1`, with the
  pagination rewritten to a single page (`total` 2, `hasNext` false) and a
  fixed `meta.timestamp`.
- `application.json`: `GET /api/v1/applications/git`.

`platforms` carries the catalog v2 definition fields (`install`, plus any
app-level base fields such as `depends_on`, `verify`, `hooks`, or
`config_files`). Re-record both files when the registry routes change,
and update the contract expectations in `client_test.go` with them.
