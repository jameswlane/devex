import { readFileSync } from "node:fs";
import path from "node:path";
import { beforeEach, describe, expect, it, vi } from "vitest";
import * as yaml from "yaml";

vi.mock("@/lib/redis", () => ({
	redis: {
		get: vi.fn().mockResolvedValue(null),
		set: vi.fn(),
		incr: vi.fn(),
		expire: vi.fn(),
		del: vi.fn(),
		exists: vi.fn(),
	},
}));

vi.mock("@/lib/logger", () => ({
	logger: { debug: vi.fn(), info: vi.fn(), warn: vi.fn(), error: vi.fn() },
}));

import {
	type ApplicationYaml,
	applicationPlatformData,
	platformDocuments,
} from "@/lib/application-platforms";
import { transformationService } from "@/lib/transformation-service";

const catalog = path.resolve(__dirname, "../../../cli/config/applications");
const loadApp = (file: string) =>
	yaml.parse(
		readFileSync(path.join(catalog, file), "utf-8"),
	) as ApplicationYaml;

describe("application platforms (#479, #857)", () => {
	beforeEach(() => vi.clearAllMocks());

	it("syncs desktop_environments and catalog v2 install options as written", () => {
		const bat = loadApp("development/bat.yaml");
		const data = applicationPlatformData(bat);

		expect(data.desktopEnvironments).toEqual(["all"]);
		expect(data.platforms.install).toEqual(bat.install);
		expect(data.platforms.install[0]).toMatchObject({
			provider: "apt",
			platforms: ["debian", "ubuntu"],
			apt: { packages: ["bat"] },
		});
		expect(data).toMatchObject({
			supportsLinux: true,
			supportsMacOS: true,
			supportsWindows: true,
		});
	});

	it("syncs unscoped install options as supporting all platforms", () => {
		const mysql = loadApp("databases/mysql.yaml");
		const data = applicationPlatformData(mysql);

		expect(data.platforms.install).toEqual(mysql.install);
		expect(data.platforms.install[0]).toMatchObject({ provider: "docker" });
		expect(
			data.supportsLinux && data.supportsMacOS && data.supportsWindows,
		).toBe(true);
	});

	it("serves the full stored v2 document from the registry transformation", async () => {
		const bat = applicationPlatformData(loadApp("development/bat.yaml"));
		// The shape /api/v1/registry passes in: raw rows from the database.
		const [app] = await transformationService.transformApplications([
			{
				name: "bat",
				description: "A cat(1) clone with wings",
				category: "Utilities",
				official: false,
				default: true,
				tags: [],
				desktopEnvironments: bat.desktopEnvironments,
				githubPath: "apps/cli/config/applications/development/bat.yaml",
				platforms: bat.platforms,
			},
		]);

		expect(app.platforms).toEqual(bat.platforms);
		expect(app.platforms.install[0]?.provider).toBe("apt");
		expect(app.desktopEnvironments).toEqual(["all"]);
		// List and registry responses go through the same function, so
		// transforming an already-converted document changes nothing.
		expect(platformDocuments(app.platforms)).toEqual(app.platforms);
	});

	it("preserves app-level v2 fields and defaults install to an empty array", () => {
		expect(
			platformDocuments({
				install: [{ provider: "docker", docker: { packages: ["mysql:8"] } }],
				depends_on: ["docker"],
			}),
		).toEqual({
			install: [{ provider: "docker", docker: { packages: ["mysql:8"] } }],
			depends_on: ["docker"],
		});
		expect(platformDocuments(null)).toEqual({
			install: [],
		});
	});
});
