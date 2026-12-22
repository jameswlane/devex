/**
 * @vitest-environment jsdom
 */

import { render } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { PluginCard } from "@/components/plugin-card";
import type { PluginResponse } from "@/lib/types/registry";

function plugin(supports: Record<string, unknown>): PluginResponse {
	return {
		name: "package-manager-apt",
		description: "APT",
		type: "package-manager",
		priority: 10,
		status: "active",
		platforms: ["linux"],
		downloadCount: 0,
		supports,
	} as unknown as PluginResponse;
}

describe("PluginCard capabilities", () => {
	it("shows and counts only boolean supports entries", () => {
		const { container } = render(
			<PluginCard
				plugin={plugin({
					distributions: ["debian", "ubuntu"],
					install: true,
					item_from_operand: { pattern: "x" },
					remove: true,
					detect: ["apt-get"],
					update: false,
					search: true,
				})}
			/>,
		);
		const text = container.textContent ?? "";
		expect(text).toContain("Capabilities:");
		expect(text).toContain("install: true");
		expect(text).toContain("remove: true");
		expect(text).toContain("update: false");
		expect(text).not.toContain("search: true");
		expect(text).toContain("+1 more");
		expect(text).not.toContain("distributions");
		expect(text).not.toContain("item_from_operand");
		expect(text).not.toContain("[object Object]");
	});

	it("hides the section when supports has no boolean entries", () => {
		const { container } = render(
			<PluginCard plugin={plugin({ distributions: ["debian"] })} />,
		);
		expect(container.textContent).not.toContain("Capabilities:");
	});
});
