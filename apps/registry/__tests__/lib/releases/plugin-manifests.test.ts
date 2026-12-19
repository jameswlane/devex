import { readdirSync, readFileSync } from "node:fs";
import path from "node:path";
import { describe, expect, it } from "vitest";
import { releasePayloadSchema } from "../../../lib/releases/contract";
import {
	parseMetadataYaml,
	parsePluginTag,
} from "../../../lib/releases/github-release-payload";

// Every plugin's metadata.yaml must pass the release contract before a
// release is published: GoReleaser publishes before the registry is told,
// so a manifest the registry refuses would leave a release unrecorded.
const packages = path.resolve(__dirname, "../../../../../packages");
const plugins = readdirSync(packages, { withFileTypes: true })
	.filter((entry) => entry.isDirectory())
	.map((entry) => entry.name)
	.filter((name) => {
		try {
			readFileSync(path.join(packages, name, "metadata.yaml"));
			return true;
		} catch {
			return false;
		}
	});

describe("plugin manifests meet the release contract", () => {
	it("finds the plugin manifests", () => {
		expect(plugins).toContain("package-manager-brew");
	});

	it.each(plugins)("%s", (plugin) => {
		const info = parsePluginTag(`packages/${plugin}/v1.0.0`);
		if (!info) throw new Error(`no plugin tag for ${plugin}`);
		const metadata = parseMetadataYaml(
			readFileSync(path.join(packages, plugin, "metadata.yaml"), "utf8"),
			info,
		);
		const result = releasePayloadSchema.shape.metadata.safeParse(metadata);
		expect(result.success, JSON.stringify(result.error?.issues)).toBe(true);
	});
});
