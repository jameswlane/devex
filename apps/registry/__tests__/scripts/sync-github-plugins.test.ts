import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { PrismaClient } from "../../generated/prisma/client";
import { githubApi } from "../../lib/github-api";
import { recordPluginRelease } from "../../lib/releases/record";
import { syncPlugins } from "../../scripts/sync-github-plugins";

vi.mock("../../lib/github-api", () => ({
	githubApi: {
		listTags: vi.fn<typeof githubApi.listTags>(),
		getReleaseByTag: vi.fn<typeof githubApi.getReleaseByTag>(),
		getFileContents: vi.fn<typeof githubApi.getFileContents>(),
	},
}));

vi.mock("../../lib/releases/record", () => ({
	recordPluginRelease: vi.fn<typeof recordPluginRelease>(),
}));

describe("sync-github-plugins", () => {
	const originalKey = process.env.REVALIDATE_API_KEY;
	const originalUrl = process.env.REGISTRY_URL;
	afterEach(() => {
		if (originalKey === undefined) delete process.env.REVALIDATE_API_KEY;
		else process.env.REVALIDATE_API_KEY = originalKey;
		if (originalUrl === undefined) delete process.env.REGISTRY_URL;
		else process.env.REGISTRY_URL = originalUrl;
	});
	const validChecksum = "c".repeat(64);

	const mockPrisma = {
		plugin: {
			count: vi.fn<() => Promise<number>>().mockResolvedValue(5),
		},
		application: {
			count: vi.fn<() => Promise<number>>().mockResolvedValue(2),
		},
		config: {
			count: vi.fn<() => Promise<number>>().mockResolvedValue(1),
		},
		stack: {
			count: vi.fn<() => Promise<number>>().mockResolvedValue(1),
		},
		registryStats: {
			upsert: vi
				.fn<() => Promise<Record<string, never>>>()
				.mockResolvedValue({}),
		},
		syncLog: {
			create: vi
				.fn<() => Promise<Record<string, never>>>()
				.mockResolvedValue({}),
		},
		$disconnect: vi.fn<() => Promise<void>>().mockResolvedValue(undefined),
	} as unknown as PrismaClient;

	beforeEach(() => {
		vi.clearAllMocks();
		delete process.env.REVALIDATE_API_KEY;
		delete process.env.REGISTRY_URL;
		delete process.env.SYNC_TAG;
		global.fetch = vi.fn<typeof fetch>();
		vi.mocked(githubApi.getFileContents).mockResolvedValue({
			content: Buffer.from(
				"type: tool\ndescription: Test plugin\nplatforms:\n  linux: {}\n",
			).toString("base64"),
		});
		vi.mocked(recordPluginRelease).mockResolvedValue({
			pluginId: "plugin-1",
			versionCreated: true,
			latestChanged: true,
		});
	});

	function createMockTag(
		name: string,
		sha = "1234567890abcdef1234567890abcdef12345678",
	) {
		return {
			name,
			commit: { sha },
		};
	}

	function createMockRelease(
		tagName: string,
		version: string,
		options: {
			prerelease?: boolean;
			isArchive?: boolean;
			isWindows?: boolean;
		} = {},
	) {
		const isArchive = options.isArchive ?? true;
		const isWindows = options.isWindows ?? false;
		const ext = isWindows ? ".zip" : isArchive ? ".tar.gz" : "";
		const os = isWindows ? "windows" : "linux";
		const binaryName = `devex-plugin-tool-git_${version}_${os}_amd64${ext}`;

		return {
			html_url: `https://github.com/jameswlane/devex/releases/tag/${tagName}`,
			prerelease: options.prerelease ?? false,
			published_at: "2026-10-27T12:00:00Z",
			assets: [
				{
					name: binaryName,
					size: 1024,
					browser_download_url: `https://github.com/download/${binaryName}`,
				},
				{
					name: "checksums.txt",
					size: 128,
					browser_download_url: "https://github.com/download/checksums.txt",
				},
			],
		};
	}

	it("handles pagination over 2+ pages and processes all tags in ascending semver order", () => {
		const page1 = Array.from({ length: 100 }, (_, i) =>
			createMockTag(`packages/dummy-tool/v0.0.${i + 1}`),
		);
		const page2 = [
			createMockTag("packages/tool-git/v1.0.0"),
			createMockTag("packages/tool-git/v0.1.0"),
		];

		vi.mocked(githubApi.listTags)
			.mockResolvedValueOnce(page1)
			.mockResolvedValueOnce(page2);

		vi.mocked(githubApi.getReleaseByTag).mockImplementation(
			(_owner, _repo, tag) => {
				const version = tag.slice(tag.lastIndexOf("/v") + 2);
				return Promise.resolve(createMockRelease(tag, version));
			},
		);

		vi.mocked(global.fetch).mockImplementation((input) => {
			const url = String(input);
			if (url.includes("checksums.txt")) {
				return Promise.resolve(
					new Response(
						`${validChecksum}  devex-plugin-tool-git_1.0.0_linux_amd64.tar.gz\n` +
							`${validChecksum}  devex-plugin-tool-git_0.1.0_linux_amd64.tar.gz\n` +
							`${validChecksum}  devex-plugin-dummy-tool_0.0.1_linux_amd64.tar.gz\n`,
					),
				);
			}
			return Promise.resolve(new Response(null, { status: 404 }));
		});

		vi.mocked(recordPluginRelease).mockResolvedValue({
			pluginId: "plugin-1",
			versionCreated: true,
			latestChanged: true,
		});

		return syncPlugins({
			tag: "packages/tool-git/v1.0.0",
			prisma: mockPrisma,
		}).then((res) => {
			expect(githubApi.listTags).toHaveBeenCalledTimes(2);
			expect(res.succeeded).toBe(1);
			expect(recordPluginRelease).toHaveBeenCalledWith(
				mockPrisma,
				expect.objectContaining({
					plugin: "tool-git",
					version: "1.0.0",
				}),
				"sync",
			);
		});
	});

	it("sorts tags in semver order before invoking recordPluginRelease", async () => {
		const tags = [
			createMockTag("packages/tool-git/v1.0.0"),
			createMockTag("packages/tool-git/v0.1.0"),
			createMockTag("packages/tool-git/v0.2.0"),
		];

		vi.mocked(githubApi.listTags).mockResolvedValueOnce(tags);

		vi.mocked(githubApi.getReleaseByTag).mockImplementation(
			(_owner, _repo, tag) => {
				const version = tag.slice(tag.lastIndexOf("/v") + 2);
				return Promise.resolve(createMockRelease(tag, version));
			},
		);

		vi.mocked(global.fetch).mockImplementation((input) => {
			const url = String(input);
			if (url.includes("checksums.txt")) {
				return Promise.resolve(
					new Response(
						`${validChecksum}  devex-plugin-tool-git_0.1.0_linux_amd64.tar.gz\n` +
							`${validChecksum}  devex-plugin-tool-git_0.2.0_linux_amd64.tar.gz\n` +
							`${validChecksum}  devex-plugin-tool-git_1.0.0_linux_amd64.tar.gz\n`,
					),
				);
			}
			return Promise.resolve(new Response(null, { status: 404 }));
		});

		vi.mocked(recordPluginRelease).mockResolvedValue({
			pluginId: "plugin-1",
			versionCreated: true,
			latestChanged: true,
		});

		const warning = vi.spyOn(console, "warn").mockImplementation(() => {});
		await syncPlugins({ prisma: mockPrisma });
		expect(warning).toHaveBeenCalledWith(
			expect.stringContaining(
				"REVALIDATE_API_KEY and REGISTRY_URL must be configured",
			),
		);
		warning.mockRestore();

		expect(recordPluginRelease).toHaveBeenCalledTimes(3);
		const recordedVersions = vi
			.mocked(recordPluginRelease)
			.mock.calls.map((call) => call[1].version);
		expect(recordedVersions).toEqual(["0.1.0", "0.2.0", "1.0.0"]);
	});

	it("skips plugin-sdk tags, which are a library rather than a plugin", async () => {
		const tags = [
			createMockTag("packages/plugin-sdk/v0.3.0"),
			createMockTag("packages/tool-git/v1.0.0"),
		];
		vi.mocked(githubApi.listTags).mockResolvedValueOnce(tags);
		vi.mocked(githubApi.getReleaseByTag).mockImplementation(
			(_owner, _repo, tag) =>
				Promise.resolve(
					createMockRelease(tag, tag.slice(tag.lastIndexOf("/v") + 2)),
				),
		);
		vi.mocked(global.fetch).mockImplementation((input) => {
			const url = String(input);
			return Promise.resolve(
				url.includes("checksums.txt")
					? new Response(
							`${validChecksum}  devex-plugin-tool-git_1.0.0_linux_amd64.tar.gz\n`,
						)
					: new Response(null, { status: 404 }),
			);
		});
		vi.mocked(recordPluginRelease).mockResolvedValue({
			pluginId: "plugin-1",
			versionCreated: true,
			latestChanged: true,
		});

		const result = await syncPlugins({ prisma: mockPrisma });

		expect(githubApi.getReleaseByTag).not.toHaveBeenCalledWith(
			expect.anything(),
			expect.anything(),
			"packages/plugin-sdk/v0.3.0",
		);
		expect(recordPluginRelease).toHaveBeenCalledTimes(1);
		expect(result.failed).toEqual([]);
	});

	it("skips invalid releases and continues processing remaining tags", async () => {
		const tags = [
			createMockTag("packages/tool-git/v0.1.0"),
			createMockTag("packages/tool-git/v0.2.0"), // Missing release -> will fail/skip
			createMockTag("packages/tool-git/v1.0.0"),
		];

		vi.mocked(githubApi.listTags).mockResolvedValueOnce(tags);

		vi.mocked(githubApi.getReleaseByTag).mockImplementation(
			(_owner, _repo, tag) => {
				if (tag === "packages/tool-git/v0.2.0") {
					return Promise.resolve(null);
				}
				const version = tag.slice(tag.lastIndexOf("/v") + 2);
				return Promise.resolve(createMockRelease(tag, version));
			},
		);

		vi.mocked(global.fetch).mockImplementation((input) => {
			const url = String(input);
			if (url.includes("checksums.txt")) {
				return Promise.resolve(
					new Response(
						`${validChecksum}  devex-plugin-tool-git_0.1.0_linux_amd64.tar.gz\n` +
							`${validChecksum}  devex-plugin-tool-git_1.0.0_linux_amd64.tar.gz\n`,
					),
				);
			}
			return Promise.resolve(new Response(null, { status: 404 }));
		});

		vi.mocked(recordPluginRelease).mockResolvedValue({
			pluginId: "plugin-1",
			versionCreated: true,
			latestChanged: true,
		});

		const result = await syncPlugins({ prisma: mockPrisma });

		expect(result.succeeded).toBe(2);
		expect(result.failed).toEqual(["packages/tool-git/v0.2.0"]);
		expect(recordPluginRelease).toHaveBeenCalledTimes(2);
	});

	it("sets archiveEntry for archive binaries (.tar.gz and .zip on windows)", async () => {
		const tags = [createMockTag("packages/tool-git/v1.0.0")];
		vi.mocked(githubApi.listTags).mockResolvedValueOnce(tags);

		vi.mocked(githubApi.getReleaseByTag).mockResolvedValueOnce({
			html_url:
				"https://github.com/jameswlane/devex/releases/tag/packages/tool-git/v1.0.0",
			prerelease: false,
			published_at: "2026-10-27T12:00:00Z",
			assets: [
				{
					name: "devex-plugin-tool-git_1.0.0_linux_amd64.tar.gz",
					size: 1024,
					browser_download_url: "https://github.com/download/linux.tar.gz",
				},
				{
					name: "devex-plugin-tool-git_1.0.0_windows_amd64.zip",
					size: 2048,
					browser_download_url: "https://github.com/download/windows.zip",
				},
				{
					name: "checksums.txt",
					size: 128,
					browser_download_url: "https://github.com/download/checksums.txt",
				},
			],
		});

		vi.mocked(global.fetch).mockImplementation((input) => {
			const url = String(input);
			if (url.includes("checksums.txt")) {
				return Promise.resolve(
					new Response(
						`${validChecksum}  devex-plugin-tool-git_1.0.0_linux_amd64.tar.gz\n` +
							`${validChecksum}  devex-plugin-tool-git_1.0.0_windows_amd64.zip\n`,
					),
				);
			}
			return Promise.resolve(new Response(null, { status: 404 }));
		});

		vi.mocked(recordPluginRelease).mockResolvedValue({
			pluginId: "plugin-1",
			versionCreated: true,
			latestChanged: true,
		});

		await syncPlugins({ prisma: mockPrisma });

		expect(recordPluginRelease).toHaveBeenCalledWith(
			mockPrisma,
			expect.objectContaining({
				binaries: expect.objectContaining({
					"linux-amd64": expect.objectContaining({
						format: "tar.gz",
						archiveEntry: "devex-plugin-tool-git",
					}),
					"windows-amd64": expect.objectContaining({
						format: "zip",
						archiveEntry: "devex-plugin-tool-git.exe",
					}),
				}),
			}),
			"sync",
		);
	});

	it("detects prerelease from version string and release flag", async () => {
		const tags = [
			createMockTag("packages/tool-git/v1.0.0-rc.1"),
			createMockTag("packages/tool-git/v1.0.0"),
		];
		vi.mocked(githubApi.listTags).mockResolvedValueOnce(tags);

		vi.mocked(githubApi.getReleaseByTag).mockImplementation(
			(_owner, _repo, tag) => {
				const version = tag.slice(tag.lastIndexOf("/v") + 2);
				const isPrerelease = tag.includes("-rc") || tag.includes("1.0.0-");
				return Promise.resolve(
					createMockRelease(tag, version, { prerelease: isPrerelease }),
				);
			},
		);

		vi.mocked(global.fetch).mockImplementation((input) => {
			const url = String(input);
			if (url.includes("checksums.txt")) {
				return Promise.resolve(
					new Response(
						`${validChecksum}  devex-plugin-tool-git_1.0.0-rc.1_linux_amd64.tar.gz\n` +
							`${validChecksum}  devex-plugin-tool-git_1.0.0_linux_amd64.tar.gz\n`,
					),
				);
			}
			return Promise.resolve(new Response(null, { status: 404 }));
		});

		vi.mocked(recordPluginRelease).mockResolvedValue({
			pluginId: "plugin-1",
			versionCreated: true,
			latestChanged: false,
		});

		await syncPlugins({ prisma: mockPrisma });

		const payloads = vi.mocked(recordPluginRelease).mock.calls.map((c) => c[1]);
		expect(payloads[0].prerelease).toBe(true);
		expect(payloads[1].prerelease).toBe(false);
	});

	it("skips a tag without recording it when metadata cannot be fetched", async () => {
		const badTag = "packages/tool-bad/v1.0.0";
		const goodTag = "packages/tool-git/v1.0.0";
		vi.mocked(githubApi.listTags).mockResolvedValueOnce([
			createMockTag(badTag),
			createMockTag(goodTag),
		]);
		vi.mocked(githubApi.getReleaseByTag).mockImplementation(
			(_owner, _repo, tag) => {
				const release = createMockRelease(tag, "1.0.0");
				if (tag === badTag) {
					release.assets[0].name =
						"devex-plugin-tool-bad_1.0.0_linux_amd64.tar.gz";
				}
				return Promise.resolve(release);
			},
		);
		vi.mocked(githubApi.getFileContents).mockImplementation(
			(_owner, _repo, path) =>
				Promise.resolve(
					path.includes("tool-bad")
						? null
						: {
								content: Buffer.from(
									"type: tool\ndescription: Test plugin\nplatforms:\n  linux: {}\n",
								).toString("base64"),
							},
				),
		);
		vi.mocked(global.fetch).mockImplementation((input) => {
			const url = String(input);
			if (url.includes("checksums.txt")) {
				return Promise.resolve(
					new Response(
						`${validChecksum}  devex-plugin-tool-bad_1.0.0_linux_amd64.tar.gz\n` +
							`${validChecksum}  devex-plugin-tool-git_1.0.0_linux_amd64.tar.gz\n`,
					),
				);
			}
			return Promise.resolve(new Response(null, { status: 404 }));
		});

		const result = await syncPlugins({ prisma: mockPrisma });

		expect(result).toEqual({
			total: 2,
			succeeded: 1,
			failed: [badTag],
		});
		expect(recordPluginRelease).toHaveBeenCalledTimes(1);
		expect(recordPluginRelease).toHaveBeenCalledWith(
			mockPrisma,
			expect.objectContaining({ plugin: "tool-git" }),
			"sync",
		);
	});

	it("records each version with the metadata.yaml at its own tag (#928)", async () => {
		const oldTag = "packages/tool-git/v0.1.0";
		const newTag = "packages/tool-git/v1.0.0";
		const base =
			"type: tool\ndescription: Test plugin\nplatforms:\n  linux: {}\n";
		const oldManifest = `${base}api_version: "v1"\n`;
		const newManifest = `${base}api_version: 2\nprovides:\n  - git\nrequires:\n  - git\n`;
		vi.mocked(githubApi.listTags).mockResolvedValueOnce([
			createMockTag(oldTag),
			createMockTag(newTag),
		]);
		vi.mocked(githubApi.getReleaseByTag).mockImplementation(
			(_owner, _repo, tag) => {
				const version = tag.slice(tag.lastIndexOf("/v") + 2);
				return Promise.resolve(createMockRelease(tag, version));
			},
		);
		// The old tag is only reachable through the contents API fallback.
		vi.mocked(githubApi.getFileContents).mockImplementation(
			(_owner, _repo, _path, ref) =>
				Promise.resolve(
					ref === `refs/tags/${oldTag}`
						? { content: Buffer.from(oldManifest).toString("base64") }
						: null,
				),
		);
		vi.mocked(global.fetch).mockImplementation((input) => {
			const url = String(input);
			if (url.includes("checksums.txt")) {
				return Promise.resolve(
					new Response(
						`${validChecksum}  devex-plugin-tool-git_0.1.0_linux_amd64.tar.gz\n` +
							`${validChecksum}  devex-plugin-tool-git_1.0.0_linux_amd64.tar.gz\n`,
					),
				);
			}
			if (
				url ===
				`https://raw.githubusercontent.com/jameswlane/devex/refs/tags/${newTag}/packages/tool-git/metadata.yaml`
			) {
				return Promise.resolve(new Response(newManifest));
			}
			return Promise.resolve(new Response(null, { status: 404 }));
		});

		await syncPlugins({ prisma: mockPrisma });

		const payloads = vi.mocked(recordPluginRelease).mock.calls.map((c) => c[1]);
		const byVersion = Object.fromEntries(payloads.map((p) => [p.version, p]));
		expect(byVersion["0.1.0"].metadata.requires).toEqual([]);
		expect(byVersion["0.1.0"].metadata.provides).toEqual([]);
		expect(byVersion["1.0.0"].metadata.requires).toEqual(["git"]);
		expect(byVersion["1.0.0"].metadata.provides).toEqual(["git"]);
		const fetchedUrls = vi
			.mocked(global.fetch)
			.mock.calls.map((c) => String(c[0]));
		expect(fetchedUrls.some((u) => u.includes("/main/"))).toBe(false);
	});

	it("records a tag that predates metadata.yaml without main's declarations", async () => {
		const legacyTag = "packages/tool-git/v0.0.1";
		vi.mocked(githubApi.listTags).mockResolvedValueOnce([
			createMockTag(legacyTag),
		]);
		vi.mocked(githubApi.getReleaseByTag).mockResolvedValue(
			createMockRelease(legacyTag, "0.0.1"),
		);
		vi.mocked(githubApi.getFileContents).mockRejectedValue(
			Object.assign(new Error("Not Found"), { status: 404 }),
		);
		vi.mocked(global.fetch).mockImplementation((input) => {
			const url = String(input);
			if (url.includes("checksums.txt")) {
				return Promise.resolve(
					new Response(
						`${validChecksum}  devex-plugin-tool-git_0.0.1_linux_amd64.tar.gz\n`,
					),
				);
			}
			if (url.includes("/main/packages/tool-git/metadata.yaml")) {
				return Promise.resolve(
					new Response(
						"type: tool\ndescription: Test plugin\nplatforms:\n  linux: {}\nsdk_version: 1.2.0\napi_version: 2\nprovides:\n  - git\nroles:\n  - vcs\nrequires:\n  - git\n",
					),
				);
			}
			return Promise.resolve(new Response(null, { status: 404 }));
		});

		const result = await syncPlugins({ prisma: mockPrisma });

		expect(result.succeeded).toBe(1);
		const payload = vi.mocked(recordPluginRelease).mock.calls[0][1];
		expect(payload.version).toBe("0.0.1");
		expect(payload.metadata.description).toBe("Test plugin");
		expect(payload.metadata.apiVersion).toBeUndefined();
		expect(payload.metadata.sdkVersion).toBeUndefined();
		expect(payload.metadata.roles).toEqual([]);
		expect(payload.metadata.provides).toEqual([]);
		expect(payload.metadata.requires).toEqual([]);
	});

	it("throws if all tags fail to sync", async () => {
		const tags = [createMockTag("packages/tool-git/v1.0.0")];
		vi.mocked(githubApi.listTags).mockResolvedValueOnce(tags);
		vi.mocked(githubApi.getReleaseByTag).mockResolvedValueOnce(null);

		await expect(syncPlugins({ prisma: mockPrisma })).rejects.toThrow(
			"Failed to sync all 1 tag(s)",
		);
	});

	it("throws if single-tag requested is not found", async () => {
		const tags = [createMockTag("packages/tool-git/v1.0.0")];
		vi.mocked(githubApi.listTags).mockResolvedValueOnce(tags);

		await expect(
			syncPlugins({
				tag: "packages/non-existent/v1.0.0",
				prisma: mockPrisma,
			}),
		).rejects.toThrow("Tag packages/non-existent/v1.0.0 was not found");
	});
});
