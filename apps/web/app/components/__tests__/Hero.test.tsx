/**
 * @vitest-environment jsdom
 */

import { act, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { Hero } from "../Hero";

const UNIX = "curl -fsSL https://get.devex.sh/install | bash";
const WINDOWS = "irm https://get.devex.sh/install.ps1 | iex";

const writeText = vi.fn<(text: string) => Promise<void>>();

function visitWith(userAgent: string) {
	vi.stubGlobal("navigator", { userAgent, clipboard: { writeText } });
	render(<Hero />);
}

// The main command sits next to the copy button
function mainCommand() {
	return screen.getByTitle("Copy to clipboard").previousElementSibling;
}

describe("Hero", () => {
	beforeEach(() => {
		vi.useFakeTimers();
		writeText.mockReset().mockResolvedValue(undefined);
	});

	afterEach(() => {
		vi.useRealTimers();
		vi.unstubAllGlobals();
	});

	it.each([
		["Mozilla/5.0 (Windows NT 10.0; Win64; x64)", WINDOWS, /PowerShell/],
		["Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)", UNIX, /Terminal/],
		["Mozilla/5.0 (X11; Linux x86_64)", UNIX, /Terminal/],
	])("picks the install command for %s", (userAgent, command, description) => {
		visitWith(userAgent);

		expect(mainCommand()).toHaveTextContent(command);
		expect(screen.getByText(description)).toBeInTheDocument();
	});

	it("copies the command of the platform the visitor selects", async () => {
		visitWith("Mozilla/5.0 (X11; Linux x86_64)");

		fireEvent.click(screen.getByRole("button", { name: "Windows" }));
		await act(async () => {
			fireEvent.click(screen.getByTitle("Copy to clipboard"));
		});

		expect(writeText).toHaveBeenCalledWith(WINDOWS);
		expect(screen.getByTitle("Copy to clipboard")).toHaveTextContent("Copied!");
		await act(() => vi.advanceTimersByTimeAsync(2000));
		expect(screen.getByTitle("Copy to clipboard")).toHaveTextContent("Copy");
		expect(screen.getByTitle("Copy to clipboard")).toBeEnabled();
	});

	it("says so when the browser refuses to copy, then allows another try", async () => {
		const consoleError = vi
			.spyOn(console, "error")
			.mockImplementation(() => {});
		writeText.mockRejectedValue(new Error("denied"));
		visitWith("Mozilla/5.0 (X11; Linux x86_64)");

		await act(async () => {
			fireEvent.click(screen.getByTitle("Copy to clipboard"));
		});

		expect(screen.getByTitle("Copy to clipboard")).toHaveTextContent("Failed!");
		await act(() => vi.advanceTimersByTimeAsync(3000));
		expect(screen.getByTitle("Copy to clipboard")).toBeEnabled();
		consoleError.mockRestore();
	});
});
