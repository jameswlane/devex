/**
 * @vitest-environment jsdom
 */

import { act, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiErrorFallback } from "../ApiErrorFallback";

describe("ApiErrorFallback", () => {
	beforeEach(() => {
		vi.useFakeTimers();
	});

	afterEach(() => {
		vi.useRealTimers();
	});

	it.each([
		["Failed to fetch", "Connection Problem"],
		["Request timeout", "Request Timed Out"],
		["Failed to fetch tools: 500 Internal Server Error", "Server Error"],
		["Failed to fetch tools: 503 Service Unavailable", "Server Error"],
	])("describes %j as %s", (message, title) => {
		render(<ApiErrorFallback error={new Error(message)} retry={vi.fn()} />);

		expect(screen.getByRole("heading")).toHaveTextContent(title);
	});

	it("shows the message of an error it can't classify", () => {
		render(
			<ApiErrorFallback error={new Error("Bad filter")} retry={vi.fn()} />,
		);

		expect(screen.getByRole("heading")).toHaveTextContent("API Error");
		expect(screen.getByText("Bad filter")).toBeInTheDocument();
	});

	it("waits longer before each retry and shows the real wait", async () => {
		const retry = vi.fn();
		render(<ApiErrorFallback error={new Error("x")} retry={retry} />);

		for (const [index, seconds] of [1, 3, 5].entries()) {
			fireEvent.click(screen.getByRole("button", { name: /Retry/ }));
			expect(
				screen.getByRole("button", { name: `Retrying... (${seconds}s)` }),
			).toBeDisabled();

			await act(() => vi.advanceTimersByTimeAsync(seconds * 1000 - 1));
			expect(retry).toHaveBeenCalledTimes(index);
			await act(() => vi.advanceTimersByTimeAsync(1));
			expect(retry).toHaveBeenCalledTimes(index + 1);
		}
	});

	it("offers more help as retries fail and stops after five", async () => {
		const retry = vi.fn();
		render(<ApiErrorFallback error={new Error("x")} retry={retry} />);
		const clickRetry = async () => {
			fireEvent.click(screen.getByRole("button", { name: /Retry/ }));
			await act(() => vi.advanceTimersByTimeAsync(10_000));
		};

		await clickRetry();
		expect(screen.queryByText(/Troubleshooting Tips/)).not.toBeInTheDocument();
		await clickRetry();
		expect(screen.getByText(/Troubleshooting Tips/)).toBeInTheDocument();
		expect(
			screen.queryByRole("button", { name: /Refresh Page/ }),
		).not.toBeInTheDocument();
		await clickRetry();
		expect(
			screen.getByRole("button", { name: /Refresh Page/ }),
		).toBeInTheDocument();
		await clickRetry();
		await clickRetry();

		expect(
			screen.getByRole("button", { name: "Max retries reached" }),
		).toBeDisabled();
		expect(retry).toHaveBeenCalledTimes(5);
	});
});
