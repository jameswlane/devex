# DevEx Cloud (`@devex/cloud`)

Browser-only Next.js setup editor live at [cloud.devex.sh](https://cloud.devex.sh). Assemble Ubuntu or Debian setups from a ten-application catalog in the browser and export one `applications.yaml` file for the DevEx CLI.

## Current Scope

- **Browser-only storage**: No account, server-side storage, or sync. Setups live in your browser's `localStorage` (`devex.workspace`).
- **Platform and catalog**: Supports **Ubuntu** and **Debian** with a catalog of ten applications.
- **Versioned JSON backup and restore**: Export all setups as a versioned JSON snapshot (`version: 1`). Restoring a backup replaces the entire current workspace after confirmation.
- **CLI YAML export**: Download one `applications.yaml` file for a setup. Exported apps are installed by name. The export only contains install entries from the selected catalog subset (not a full workspace backup—use JSON backup to preserve multiple setups and tags).
- **No backend services**: No environment variables, database migrations, authentication, telemetry, hosted accounts, or server-side writes.

## Running Locally

From the repository root:

```bash
pnpm install --frozen-lockfile
pnpm --filter @devex/cloud dev
```

Open [http://localhost:3000](http://localhost:3000) in your browser.

## Health Endpoint

`GET /api/health` returns JSON confirming the app is running in browser-storage mode:

```json
{ "status": "ok", "storage": "browser" }
```

## Local Verification

With the dev server running:

```bash
curl -sS http://localhost:3000/api/health
```

Run package checks from the repository root:

```bash
pnpm --filter @devex/cloud lint
pnpm --filter @devex/cloud typecheck
pnpm --filter @devex/cloud test
pnpm --filter @devex/cloud build
```

## Cautions

- **Address-bound storage**: Browser `localStorage` is tied to the site address, so setups created on `localhost` do not appear on [cloud.devex.sh](https://cloud.devex.sh). Export a JSON backup and restore it at the other address to move setups.
- **Data loss**: Workspace data lives only in your browser's local storage and is lost if site data is cleared or you switch browsers/profiles. Importing a JSON backup replaces the entire workspace after confirmation. Export a JSON backup before restoring or clearing browser data.
- **No secrets**: Do not enter secrets, tokens, passwords, or private credentials into setup names, tags, or exported files. All data is stored unencrypted in browser storage and exported as plain text.
