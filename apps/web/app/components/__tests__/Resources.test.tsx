/**
 * @vitest-environment jsdom
 */

import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { Resources } from "../Resources";

describe("Resources", () => {
	it("links Setup Editor to cloud.devex.sh in a new tab and keeps Documentation", () => {
		render(<Resources />);

		const editor = screen.getByRole("link", { name: /Setup Editor/ });
		expect(editor).toHaveAttribute("href", "https://cloud.devex.sh");
		expect(editor).toHaveAttribute("target", "_blank");
		expect(editor).toHaveAttribute("rel", "noopener noreferrer");

		const docs = screen.getByRole("link", { name: /Documentation/ });
		expect(docs).toHaveAttribute("href", "https://docs.devex.sh");
	});
});
