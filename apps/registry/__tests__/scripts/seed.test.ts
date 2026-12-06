import { describe, expect, it } from "vitest";
import { createPlatformInfo } from "../../scripts/seed";

describe("seed createPlatformInfo", () => {
	it("normalizes catalog v2 platform documents matching sync and API", () => {
		const install = [
			{
				provider: "apt",
				platforms: ["debian", "ubuntu"],
				official: true,
				apt: { packages: ["docker-ce"] },
			},
		];
		expect(createPlatformInfo({ install, depends_on: ["curl"] })).toEqual({
			install,
			depends_on: ["curl"],
		});
	});

	it("defaults missing or null platform documents to an empty install list", () => {
		expect(createPlatformInfo({})).toEqual({ install: [] });
		expect(createPlatformInfo(null)).toEqual({ install: [] });
	});
});
