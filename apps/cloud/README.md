# DevEx Cloud (`@devex/cloud`)

Next.js setup editor live at [cloud.devex.sh](https://cloud.devex.sh). Assemble Ubuntu or Debian setups from a ten-application catalog in the browser and export one `config.yaml` file for the DevEx CLI.

## Current Scope

- **Browser-only storage**: Setups live in your browser's `localStorage` (`devex.workspace`). Signing in does not sync, upload, or share setups; clearing site data removes them, so keep a JSON backup.
- **Optional sign-in**: Signing in is optional, and the editor works the same without an account. Sign-in and sign-up live at `/sign-in` and `/sign-up` and are handled by Clerk. On [cloud.devex.sh](https://cloud.devex.sh), you can sign in with an email address.
- **Platform and catalog**: Supports **Ubuntu** and **Debian** with a catalog of ten applications.
- **Versioned JSON backup and restore**: Export all setups as a versioned JSON snapshot (`version: 1`). Restoring a backup replaces the entire current workspace after confirmation.
- **CLI YAML export**: Download one `config.yaml` file for a setup. The export lists the exact DevEx catalog names under `applications:` so the CLI uses each app's default install and hooks without redefining catalog entries. A personal definition of the same app still takes priority. Save it anywhere and run `devex install --config ./config.yaml --dry-run`, then `devex install --config ./config.yaml`; your own config and the default install stay as they are. To make the list your default, save it as `config.yaml` in your DevEx config folder (normally `~/.config/devex`), where it replaces DevEx's default app list. It is not a full workspace backup—use JSON backup to preserve multiple setups and tags.
- **No setup storage backend**: No database migrations, telemetry, or server-side setup storage.

## Running Locally

From the repository root:

```bash
pnpm install --frozen-lockfile
pnpm --filter @devex/cloud dev
```

Open [http://localhost:3000](http://localhost:3000) in your browser.

### Optional Sign-In (Local and Self-Hosted)

By default, leave both Clerk environment variables unset to run without accounts. When both are unset, the header hides the account control, `/sign-in` and `/sign-up` return 404, and the app does not contact Clerk.

To enable sign-in locally or when self-hosting, set both keys from your own Clerk application in `apps/cloud/.env.local` (see `.env.example`):

```bash
NEXT_PUBLIC_CLERK_PUBLISHABLE_KEY=pk_test_...
CLERK_SECRET_KEY=sk_test_...
```

- Set both variables together. If only one is set, sign-in stays off and the server logs a warning.
- `CLERK_SECRET_KEY` stays on the server and is never sent to the browser.
- Production Clerk keys only work on their own domain, so use Clerk development keys locally.
- Even with sign-in enabled, setups stay in the current browser and are not synced, uploaded, or shared. Clearing site data removes them, so keep a JSON backup.

## Health Endpoint

`GET /api/health` returns JSON confirming the app is running in browser-storage mode (unchanged whether sign-in is enabled or off):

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
- **Data loss**: Workspace data lives only in your browser's local storage, even when you sign in. It is not synced, uploaded, or shared, and it is lost if site data is cleared or you switch browsers/profiles. Importing a JSON backup replaces the entire workspace after confirmation. Export a JSON backup before restoring or clearing browser data.
- **No secrets**: Do not enter secrets, tokens, passwords, or private credentials into setup names, tags, or exported files. All data is stored unencrypted in browser storage and exported as plain text.
