# DevEx Cloud (`@devex/cloud`)

Local Next.js setup editor for assembling DevEx application setups in the browser and exporting a single `applications.yaml` file for the DevEx CLI.

## Current Scope

- **Browser-only storage**: Setups are stored locally in browser `localStorage` (`devex.workspace`).
- **Platform selector**: Choose **Ubuntu** or **Debian** for each setup.
- **Versioned JSON backup and restore**: Export all setups as a versioned JSON snapshot (`version: 1`). Restoring a backup replaces the entire current workspace after confirmation.
- **CLI YAML export**: Download one `applications.yaml` file for a setup. The export only contains install entries from the selected catalog subset (not a full workspace backup—use JSON backup to preserve multiple setups and tags).
- **No backend services yet**: No environment variables, database migrations, Clerk authentication, telemetry, hosted accounts, private actions, or server-side writes.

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

- **Data loss**: Workspace data lives only in your browser's local storage and is lost if site data is cleared or you switch browsers/profiles. Importing a JSON backup replaces the entire workspace after confirmation. Export a JSON backup before restoring or clearing browser data.
- **No secrets**: Do not enter secrets, tokens, passwords, or private credentials into setup names, tags, or exported files. All data is stored unencrypted in browser storage and exported as plain text.
