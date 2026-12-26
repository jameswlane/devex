import { beforeEach, describe, expect, it, vi } from "vitest";
import {
	beforeStatement,
	connectionError,
	db,
	plugin,
	statements,
} from "@/__tests__/database";

vi.mock("@/lib/logger", () => ({
	logger: { debug: vi.fn(), info: vi.fn(), warn: vi.fn(), error: vi.fn() },
}));

const { attachReleaseTags } = await import("@/lib/plugins/release-tags");

describe("attachReleaseTags", () => {
	beforeEach(() => vi.clearAllMocks());

	it("attaches the tag recorded for each plugin's current version", async () => {
		await db.orm.public.Plugin.createAll(
			["p1", "p2"].map((id) => ({ ...plugin(id), id })),
		);
		await db.orm.public.PluginVersion.createAll([
			{ pluginId: "p2", version: "1.2.3", tag: "wrong version" },
			{ pluginId: "p1", version: "1.2.3", tag: "packages/tool-git/v1.2.3" },
		]);

		const result = await attachReleaseTags([
			{ id: "p1", version: "1.2.3" },
			{ id: "p2", version: "0.1.0" },
		]);

		expect(statements.at(-1)).toMatch(
			/SELECT .*pluginId.*tag.*version.*WHERE .* OR /i,
		);
		expect(result.map((p) => p.releaseTag)).toEqual([
			"packages/tool-git/v1.2.3",
			null,
		]);
	});

	it("leaves tags null when the lookup fails", async () => {
		beforeStatement.mockImplementation(() => {
			throw connectionError();
		});
		const result = await attachReleaseTags([{ id: "p1", version: "1.2.3" }]);

		expect(result).toEqual([{ id: "p1", version: "1.2.3", releaseTag: null }]);
	});

	it("skips the query for an empty page", async () => {
		expect(await attachReleaseTags([])).toEqual([]);
		expect(statements).toEqual([]);
	});
});
