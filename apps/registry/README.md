# DevEx Plugin Registry

[![Next.js](https://img.shields.io/badge/Next.js-15.5-black?logo=next.js)](https://nextjs.org/)
[![TypeScript](https://img.shields.io/badge/TypeScript-5.x-blue?logo=typescript)](https://www.typescriptlang.org/)
[![License](https://img.shields.io/github/license/jameswlane/devex)](../../LICENSE)
[![Registry](https://img.shields.io/badge/Plugin%20Registry-36%20Plugins-green)](https://registry.devex.sh)

Centralized plugin registry and distribution platform for DevEx plugins. Manages the lifecycle, versioning, and distribution of 36+ specialized plugins for package managers and desktop environments.

## 🚀 Features

- **📦 Plugin Discovery**: Browse and search all available DevEx plugins
- **🔄 Version Management**: Track plugin versions, changelogs, and compatibility
- **📊 Analytics Dashboard**: Monitor plugin usage, downloads, and performance
- **🏗️ Automated Updates**: Continuous integration with plugin builds
- **📱 Responsive Design**: Modern, mobile-first interface
- **🔍 Advanced Search**: Filter plugins by category, platform, and features

## 🏗️ Architecture

### Registry Structure

```
apps/registry/
├── src/
│   ├── app/                 # Next.js 15 App Router
│   │   ├── (dashboard)/     # Dashboard route group
│   │   ├── api/            # API routes for plugin data
│   │   ├── plugin/         # Individual plugin pages
│   │   └── layout.tsx      # Root layout
│   ├── components/         # Registry UI components
│   │   ├── PluginCard/     # Plugin display cards
│   │   ├── SearchFilter/   # Search and filtering
│   │   ├── Analytics/      # Usage analytics
│   │   └── VersionHistory/ # Version tracking
│   ├── lib/               # Utilities and API clients
│   │   ├── registry/      # Plugin registry logic
│   │   ├── analytics/     # Analytics processing
│   │   └── api/          # API client functions
│   └── types/            # TypeScript definitions
├── public/              # Static assets and plugin metadata
│   ├── plugins/         # Plugin information and assets
│   └── icons/          # Plugin icons and badges
├── data/               # Plugin registry data
│   ├── plugins.json    # Plugin metadata
│   └── versions.json   # Version history
└── package.json       # Dependencies and scripts
```

### Technology Stack

- **Next.js 15**: React framework with App Router
- **TypeScript**: Type-safe development
- **Tailwind CSS**: Utility-first styling
- **Prisma 8**: Database ORM using a committed contract in `prisma/contract/`
- **PostgreSQL**: Production database
- **Vercel**: Hosting and deployment

## 🔌 Plugin Registry System

### Plugin Categories

#### Package Manager Plugins (30)

- **Linux**: apt, dnf, yum, pacman, yay, zypper, emerge, eopkg, xbps, apk, rpm, deb, flatpak, snap, appimage
- **macOS**: mas, macports
- **Windows**: winget, chocolatey, scoop, windows-feature
- **Cross-platform**: brew (macOS/Linux), vendor (macOS/Windows), mise, npm, pnpm, pip, docker, curlpipe
- **Nix**: nixpkgs, nixflake

#### Desktop Environment Plugins (9)

- **GNOME**, **KDE Plasma**, **XFCE**, **MATE**, **Cinnamon**
- **LXQt**, **Budgie**, **Pantheon**, **COSMIC**

#### System Tool Plugins (4)

- **tool-git**: Git configuration and credential management
- **tool-shell**: Shell setup and configuration
- **tool-stackdetector**: Automatic project stack detection
- **system-setup**: Core system optimization and setup

### Plugin Metadata Schema

```typescript
interface Plugin {
	id: string;
	name: string;
	description: string;
	category: "package-manager" | "desktop" | "system-tool";
	type: string;
	version: string;
	platforms: Platform[];
	maintainer: string;
	repository: string;
	documentation: string;
	downloads: number;
	rating: number;
	tags: string[];
	createdAt: Date;
	updatedAt: Date;
}

interface PluginVersion {
	version: string;
	changelog: string;
	compatibility: string[];
	releaseDate: Date;
	downloadUrl: string;
	checksum: string;
}
```

## 🚀 Quick Start

### Development Setup

```bash
# Install dependencies
pnpm install

# Apply pending database migrations
pnpm db:deploy

# Start development server
pnpm dev

# Open http://localhost:3000
```

### Environment Configuration

```bash
# Development
DATABASE_URL="postgresql://localhost:5432/devex_registry_dev"
NEXT_PUBLIC_REGISTRY_URL="http://localhost:3000"

# Production
DATABASE_URL="postgresql://prod-db/devex_registry"
NEXT_PUBLIC_REGISTRY_URL="https://registry.devex.sh"
```

### API Authentication

All `GET` endpoints (including `/api/v1/registry?resource=plugins` used by the CLI) are public.
Data write and admin endpoints require an `Authorization: Bearer <token>` header,
checked in constant time by `lib/auth/require-api-key.ts`:

| Secret                   | Protects                                                                                                                         |
| ------------------------ | -------------------------------------------------------------------------------------------------------------------------------- |
| `REGISTRY_ADMIN_API_KEY` | `POST /api/v1/applications`, `PUT`/`DELETE /api/v1/applications/:id`, `POST /api/v1/plugins`, `PUT`/`DELETE /api/v1/plugins/:id` |
| `REVALIDATE_API_KEY`     | `POST /api/v1/revalidate`, `POST`/`DELETE /api/v1/cache`, `POST /api/health`                                                     |

Missing or wrong tokens get `401`. If the secret is not set, the endpoint fails
closed with `503`. Successful authenticated writes are recorded through the audit
logger (application log + Redis). See `.env.example`.

The registry attempts each create, update, and delete once without retrying. After
a `5xx` response, the change may or may not have been saved, so check the row in the
database before sending the request again. The public API can still return cached data.

When `POST /api/v1/plugins` or `PUT /api/v1/plugins/:id` includes `supports`
(other than `null`), it must be a JSON object whose `categories`, `desktops`,
and `distributions` fields, if present, are arrays of strings; other keys remain
free-form. Invalid `supports` values are rejected with `400`.

```bash
curl -X POST https://registry.devex.sh/api/v1/revalidate \
  -H "Authorization: Bearer $REVALIDATE_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{"type":"all"}'
```

### Signed plugin release webhooks

`POST /api/v1/plugins/:id/releases` uses a separate
`REGISTRY_RELEASE_WEBHOOK_SECRET`, shared with the release workflow. Generate it
with `openssl rand -hex 32` and configure it in the registry environment and the
sender's secret store. An unset secret disables the endpoint with `503
CONFIGURATION_ERROR`.

The sender sets `X-DevEx-Timestamp` to Unix seconds and `X-DevEx-Signature` to
`sha256=<hex HMAC-SHA256(secret, timestamp + "." + rawBody)>`. Sign the exact
JSON request bytes; timestamps must be within 300 seconds of the registry clock.
Invalid signatures or timestamps receive `401`; invalid JSON/schema or a plugin
name that differs from the URL receives `400`. Bodies over 1 MiB receive `413`.
See `lib/releases/contract.ts` for the payload schema and shared signing vector.

A new version receives `201`; replaying a version refreshes its binaries and
release metadata and receives `200`. Stable releases at least as new as the
current latest update plugin metadata and latest binaries; older releases and
prereleases remain available in release history. Responses use `Cache-Control:
no-store`, and successful writes are audited as `release-webhook`.

## 📦 Plugin Management

### Plugin Registration

```typescript
// Register a new plugin
const plugin = await registerPlugin({
	name: "package-manager-apt",
	description: "Advanced Package Tool for Debian/Ubuntu",
	category: "package-manager",
	type: "apt",
	platforms: ["linux"],
	repository: "https://github.com/jameswlane/devex",
	maintainer: "James Lane",
});
```

### Version Management

```typescript
// Release new plugin version
const version = await releaseVersion({
	pluginId: "package-manager-apt",
	version: "1.2.0",
	changelog: "Added support for Ubuntu 24.04",
	compatibility: ["ubuntu-24.04", "debian-12"],
	binary: "./dist/devex-plugin-package-manager-apt",
});
```

### Plugin Discovery

```typescript
// Search plugins
const plugins = await searchPlugins({
	category: "package-manager",
	platforms: ["linux"],
	query: "ubuntu",
});

// Get plugin details
const plugin = await getPlugin("package-manager-apt");
const versions = await getPluginVersions("package-manager-apt");
```

## 🎨 User Interface

### Plugin Discovery Page

- **Grid/List View**: Toggle between card grid and detailed list
- **Advanced Filtering**: Filter by category, platform, rating, and tags
- **Search**: Real-time search across plugin names and descriptions
- **Sorting**: Sort by popularity, rating, recent updates, or alphabetical

### Plugin Detail Page

- **Overview**: Description, screenshots, and key features
- **Installation**: Copy-paste installation commands
- **Documentation**: Links to plugin-specific documentation
- **Versions**: Version history with changelogs
- **Analytics**: Download statistics and usage trends
- **Community**: Ratings, reviews, and issue tracking

### Analytics Dashboard

- **Registry Metrics**: Total plugins, downloads, and active users
- **Popular Plugins**: Most downloaded and highest rated
- **Platform Distribution**: Usage across different platforms
- **Growth Trends**: Plugin adoption and usage patterns

## 📊 Analytics and Monitoring

### Plugin Analytics

```typescript
interface PluginAnalytics {
	pluginId: string;
	downloads: {
		total: number;
		daily: number[];
		weekly: number[];
		monthly: number[];
	};
	platforms: {
		[platform: string]: number;
	};
	versions: {
		[version: string]: number;
	};
	userRating: {
		average: number;
		distribution: number[];
	};
}
```

### Usage Tracking

- **Download Metrics**: Track plugin downloads by version and platform
- **User Analytics**: Anonymous usage statistics and patterns
- **Performance Monitoring**: Plugin load times and success rates
- **Error Tracking**: Monitor plugin installation failures

## 🔄 Automated Updates

### CI/CD Integration

```yaml
# .github/workflows/registry-update.yml
name: Update Plugin Registry
on:
  workflow_run:
    workflows: ["Plugin Build"]
    types: [completed]

jobs:
  update-registry:
    runs-on: ubuntu-latest
    steps:
      - name: Update Plugin Metadata
        run: |
          # Update plugin versions
          # Generate new metadata
          # Deploy to registry
```

### Plugin Lifecycle

1. **Development**: Plugin development in individual repositories
2. **Build**: Automated builds via GitHub Actions
3. **Registry Update**: Automatic metadata and version updates
4. **Distribution**: Binary distribution through registry
5. **Analytics**: Usage tracking and feedback collection

## 🛡️ Security and Validation

### Plugin Validation

```typescript
interface ValidationRules {
	binarySignature: boolean;
	checksumVerification: boolean;
	securityScan: boolean;
	compatibilityTest: boolean;
	performanceTest: boolean;
}

// Validate plugin before registry acceptance
const validation = await validatePlugin(plugin, {
	binarySignature: true,
	checksumVerification: true,
	securityScan: true,
	compatibilityTest: true,
	performanceTest: false,
});
```

### Security Measures

- **Binary Signing**: All plugin binaries are cryptographically signed
- **Checksum Verification**: SHA-256 checksums for integrity verification
- **Security Scanning**: Automated vulnerability scanning
- **Sandboxed Testing**: Safe testing environment for plugin validation
- **Rate Limiting**: API rate limiting to prevent abuse

## 🔍 API Reference

### Registry API

- `GET /api/v1/registry` returns the paginated registry listing (`data.plugins[]`, `data.applications[]`, `data.configs[]`, `data.stacks[]`, `pagination`, and `stats`). Pass `?resource=plugins|applications|configs|stacks|all`, `page`, and `limit`. The CLI fetches `/api/v1/registry?resource=plugins` with `page` and `limit` pagination.
- `GET /api/v1/registry.json` returns a JSON map with `base_url`, `version`, `last_updated`, and `plugins` keyed by full plugin name (with `limit` and `offset` pagination).

Each plugin object in `/api/v1/registry` (`data.plugins[]`) and `/api/v1/registry.json` (`plugins.<name>`) includes the provider metadata declared in `metadata.yaml`:

```typescript
interface ProviderMetadata {
	api_version: number | null; // Integer plugin protocol version (e.g. 2), or null if unset/non-integer
	provides: string[];         // Catalog provider names declared by the plugin (e.g. ["mise"])
	roles: string[];            // Stack roles those providers fill (e.g. ["runtimes"])
	requires: string[];         // Catalog apps that install the provider's own tool (e.g. ["mise"])
}
```

### Plugin Version API

- `GET /api/v1/plugins/:id/versions` lists releases newest first by semantic version. Prereleases are excluded by default; pass `?include=prerelease` to include them. Each item contains `version`, `tag`, `prerelease`, `publishedAt`, and `platforms`.
- `GET /api/v1/plugins/:id/versions/:version` returns a release's URLs, SDK/API compatibility, provider metadata (`api_version`, `provides`, `roles`, `requires`), and binary metadata (`binaries`). `:version` accepts semantic versions with an optional leading `v`, or `latest` for the plugin's current `latestVersion`.
- `GET /api/v1/plugins/:id` includes `latestVersion` and up to 50 stable releases in its `versions` summary.
- `GET /api/v1/plugins/:id/download/:platform?version=:version` downloads a pinned release. Omit `version` to retain the current latest-release behavior.

For the version list and detail endpoints, `:id` accepts a plugin's full name or short name. Unknown plugins and versions return `404`; malformed versions return `400`.

### Search API

```typescript
// GET /api/search - Search plugins
interface SearchRequest {
	query?: string;
	category?: string[];
	platforms?: string[];
	tags?: string[];
	sort?: "popularity" | "rating" | "updated" | "name";
	page?: number;
	limit?: number;
}
```

### Error Handling

- Unknown `/api/*` paths return a `404` with the standard JSON error envelope (`{success: false, error: {code: "NOT_FOUND", message, timestamp, requestId}}`), so API clients always receive JSON rather than an HTML page.
- Creating or updating a plugin or application (`POST /api/v1/plugins`, `PUT /api/v1/plugins/:id`, `POST /api/v1/applications`, `PUT /api/v1/applications/:id`) with malformed JSON or a JSON `null` body returns `400` with the standard JSON error envelope and the code `INVALID_REQUEST`.
- Standard JSON error responses return the caller's `x-request-id` (letters, digits, `.`, `_`, `:`, `-`, up to 128 characters) in the `X-Request-ID` header and in `error.requestId`, log the same ID on the server, and replace a missing or malformed ID with a new one.
- A few error responses use their own JSON body instead of the standard envelope. They follow the same request ID rules but return the ID only in the `X-Request-ID` header:
  - rate-limit `429`s
  - `500`s from `/api/v1/registry.json`
  - `500`s and the "client does not support streaming" `400` from `/api/v1/registry-stream`
  - errors from `/api/v1/revalidate` (except a missing or wrong API key) and `/api/v1/plugins/:id/releases`
  - the `503` from `GET /api/health`

  When one of these is a logged server error, the log line includes that ID. `4xx` responses are not logged.

## 🧪 Testing

Tests use [Vitest](https://vitest.dev). The default environment is Node; component tests opt into jsdom. Configuration lives in `vitest.config.mts`, and `vitest.setup.ts` sets test environment variables and quiets console output. Database tests import `__tests__/database.ts`, which gives each test file its own in-process PostgreSQL (PGlite) instance built from the committed migrations. No generation step is needed before tests or type checks.

```bash
pnpm test            # run once and exit (CI uses this)
pnpm test:watch      # re-run on change
pnpm test:coverage   # run with v8 coverage (text, lcov and html in coverage/)
```

### Vitest conventions

The web and registry apps share these rules:

- Import test APIs from `vitest` in each file (`describe`, `it`, `expect`, `vi`). Globals are off.
- `vi.mock()` calls are hoisted above imports. A factory can't use top-level variables, so create shared mocks with `vi.hoisted()`.
- To get the mocked module in a test, use `await import("@/lib/x")` or a static import. `require()` doesn't go through Vitest's mocks.
- Partial mocks use an `async` factory with `await vi.importActual()`.
- When code calls a mock with `new`, the mock implementation must be a `class` or `function`. Arrow functions throw "is not a constructor".
- Use `vi.stubEnv()` and `vi.unstubAllEnvs()` to change `process.env` values. Vitest has no `replaceProperty`.
- Set the environment per file with a `@vitest-environment node` or `@vitest-environment jsdom` docblock.
- The setup file unmounts React Testing Library trees after each test. Don't add `cleanup()` to test files.

## 🚀 Deployment

### Vercel Configuration

```json
{
	"buildCommand": "pnpm build",
	"outputDirectory": ".next",
	"framework": "nextjs",
	"functions": {
		"src/app/api/**": {
			"runtime": "nodejs18.x",
			"maxDuration": 30
		}
	},
	"env": {
		"DATABASE_URL": "@database-url",
		"REGISTRY_SECRET": "@registry-secret"
	}
}
```

### Database Migrations and Schema Changes

The registry uses Prisma 8 with a committed data contract in `prisma/contract/` (`contract.json` and `contract.d.ts`). Commands that connect to PostgreSQL use the direct connection (`DIRECT_DATABASE_URL`, `DATABASE_URL`, or a direct `PRISMA_DATABASE_URL`), never `DATABASE_URL_POOLED`.

To change the schema:

1. Edit `prisma/schema.prisma`. Index names must use `map:`, not `name:`.
2. Run `pnpm db:emit` to update `prisma/contract/`. CI fails if the contract is out of date.
3. Run `pnpm db:plan --name <name>` to write `prisma/migrations/app/<timestamp>_<name>/` and a snapshot. Planning needs no database connection and starts from `prisma/migrations/app/refs/db.json`.
4. Review `migration.ts` and `ops.json` in the new migration directory.
5. Run `pnpm db:deploy` against a local database to apply pending migrations. This updates `prisma/migrations/app/refs/db.json` locally, but not in CI.
6. Run `pnpm db:verify` to check the database against the contract.
7. Commit `prisma/contract/`, the migration directory, its snapshot under `prisma/migrations/snapshots/`, and `prisma/migrations/app/refs/db.json`.

Production migrations run only through `.github/workflows/sync-registry-database.yml`, which executes `pnpm prisma db migrate` over the direct connection.

```bash
# Emit the contract after editing prisma/schema.prisma
pnpm db:emit

# Plan a migration from contract changes (offline)
pnpm db:plan --name <name>

# Apply pending migrations
pnpm db:deploy

# Verify the database against the contract
pnpm db:verify

# Seed initial plugin data
pnpm db:seed
```

## 📱 Mobile Experience

### Progressive Web App

- **Offline Support**: Cache plugin metadata for offline browsing
- **App-like Experience**: Native app feel with PWA capabilities
- **Push Notifications**: Updates about new plugins and versions
- **Quick Actions**: Direct access to frequently used plugins

### Mobile Optimization

- **Touch-Friendly**: Large touch targets and gesture support
- **Fast Loading**: Optimized for mobile networks
- **Responsive Design**: Adapts to all screen sizes
- **Dark Mode**: Built-in dark/light theme switching

## 🤝 Contributing

### Registry Development

1. Fork the repository
2. Set up local development environment
3. Create feature branch: `git checkout -b feat/registry-feature`
4. Make changes following coding standards
5. Test locally: `pnpm test && pnpm build`
6. Submit Pull Request with clear description

### Plugin Submission

1. Develop plugin following DevEx plugin standards
2. Create comprehensive documentation
3. Submit plugin metadata via API or GitHub issue
4. Await validation and security review
5. Plugin appears in registry upon approval

## 📄 License

The DevEx Plugin Registry is licensed under the [Apache-2.0 License](../../LICENSE).

---

<div align="center">

**[Visit Registry](https://registry.devex.sh)** • **[Submit Plugin](https://github.com/jameswlane/devex/issues/new?template=plugin-submission.md)** • **[API Docs](https://registry.devex.sh/docs)**

</div>

### Release cache freshness and CDN invalidation

Plugin metadata and version responses use a 60-second browser TTL and a
240-second shared CDN TTL, with mandatory revalidation rather than a stale serving
window. Download redirects remain `no-store`. Responses carry `Vercel-Cache-Tag`
values `plugin:<name>`, `plugins`, and `registry`; collection tags also cover
short-name aliases. A successful webhook write invalidates these tags, and a
successful nightly sync invalidates the collection tags.

Set **REVALIDATE_API_KEY** to the same secret in the Vercel project and the
GitHub Actions production environment. The sync workflow passes that key and
`REGISTRY_URL=https://registry.devex.sh` to the script, which sends an authenticated
`POST /api/v1/revalidate` with `{ "type": "plugin-cdn" }`. HTTPS is required and
redirects are refused. Missing configuration, non-success responses, and a
five-second timeout produce warnings without failing sync. The registry endpoint
and release webhook call `invalidateByTag` from `@vercel/functions` inside Vercel;
no Vercel account token is needed. Runtime purge failures warn without failing
release recording. Request credentials and API error bodies are never logged.

Invalidation marks CDN entries stale; the next request can receive stale content
while Vercel refreshes it in the background. Next.js `revalidateTag` addresses a
separate data cache and does not replace this CDN purge. The bounded TTL remains
the fallback when purging is unavailable. After deployment, inspect origin
headers in tests and production `Cache-Control`, `Age`, and `x-vercel-cache` with
`curl -sSI`; Vercel consumes `s-maxage` when it is the sole cache-control header.
Existing cached responses acquire tags only after being refreshed or redeployed.

References: [Vercel cache-control headers](https://vercel.com/docs/caching/cache-control-headers),
[Vercel CDN invalidate-by-tag REST API](https://vercel.com/docs/rest-api/edge-cache/invalidate-by-tag),
and [Vercel Functions tag API](https://vercel.com/docs/functions/functions-api-reference/vercel-functions-package).

### Application catalog sync

`scripts/sync-database.ts` upserts one row for each YAML file under
`apps/cli/config/applications/`. It never deletes a row just because its YAML
file is gone, because applications created through `POST /api/v1/applications`
have no YAML file. To stop serving a removed application, add its name to
`RETIRED_APPLICATIONS` in the script. Once every file has synced, the script
deletes those rows. If any file fails to sync, nothing is deleted.
