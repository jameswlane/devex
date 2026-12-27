/**
 * @vitest-environment jsdom
 */

import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import type React from "react";
import {
	afterAll,
	afterEach,
	beforeAll,
	describe,
	expect,
	it,
	vi,
} from "vitest";
import { ErrorBoundary } from "../ErrorBoundary";

// Mock the error handling module
vi.mock("../../utils/error-handling", () => ({
	handleComponentError: vi.fn((error, errorInfo) => ({
		hasError: true,
		error,
		errorInfo,
	})),
}));

import { handleComponentError } from "../../utils/error-handling";

// Component that throws an error
// Throws on version 1, so tests can recover by rerendering with another version
const ControllableComponent: React.FC<{ version: number }> = ({ version }) => {
	if (version === 1) {
		throw new Error("Version 1 error");
	}
	return <div>Version {version} loaded</div>;
};

const ThrowingComponent: React.FC<{ shouldThrow?: boolean }> = ({
	shouldThrow = true,
}) => {
	if (shouldThrow) {
		throw new Error("Test error");
	}
	return <div>No error</div>;
};

// Custom fallback component for testing
const CustomFallback: React.FC<{ error?: Error; retry: () => void }> = ({
	error,
	retry,
}) => (
	<div>
		<h1>Custom Error Fallback</h1>
		<p>Error: {error?.message}</p>
		<button type="button" onClick={retry}>
			Custom Retry
		</button>
	</div>
);

// Mock console.error to avoid noise in tests
const consoleSpy = vi.spyOn(console, "error").mockImplementation(() => {});

afterEach(() => {
	consoleSpy.mockClear();
	vi.clearAllMocks();
});

afterAll(() => {
	consoleSpy.mockRestore();
});

describe("ErrorBoundary", () => {
	describe("when no error occurs", () => {
		it("should render children normally", () => {
			render(
				<ErrorBoundary>
					<div>Child component</div>
				</ErrorBoundary>,
			);

			expect(screen.getByText("Child component")).toBeInTheDocument();
		});
	});

	describe("when an error occurs", () => {
		it("should render default error fallback", () => {
			render(
				<ErrorBoundary>
					<ThrowingComponent />
				</ErrorBoundary>,
			);

			expect(
				screen.getByText("Oops! Something went wrong"),
			).toBeInTheDocument();
			expect(screen.getByText("Test error")).toBeInTheDocument();
			expect(
				screen.getByRole("button", { name: "🔄 Try Again" }),
			).toBeInTheDocument();
		});

		it("should render custom fallback when provided", () => {
			render(
				<ErrorBoundary fallback={CustomFallback}>
					<ThrowingComponent />
				</ErrorBoundary>,
			);

			expect(screen.getByText("Custom Error Fallback")).toBeInTheDocument();
			expect(screen.getByText("Error: Test error")).toBeInTheDocument();
			expect(
				screen.getByRole("button", { name: "Custom Retry" }),
			).toBeInTheDocument();
		});

		it("should call handleComponentError when error occurs", () => {
			render(
				<ErrorBoundary>
					<ThrowingComponent />
				</ErrorBoundary>,
			);

			expect(handleComponentError).toHaveBeenCalledWith(
				expect.objectContaining({ message: "Test error" }),
				expect.objectContaining({ componentStack: expect.any(String) }),
			);
		});

		it("should show generic error message when no error message available", () => {
			// Mock handleComponentError to return error without message
			vi.mocked(handleComponentError).mockReturnValueOnce({
				hasError: true,
				error: undefined,
				errorInfo: {},
			});

			render(
				<ErrorBoundary>
					<ThrowingComponent />
				</ErrorBoundary>,
			);

			expect(
				screen.getByText(/We encountered an unexpected error/),
			).toBeInTheDocument();
		});

		it("should allow retry functionality", async () => {
			const { rerender } = render(
				<ErrorBoundary>
					<ThrowingComponent shouldThrow />
				</ErrorBoundary>,
			);

			// Error should be shown
			expect(
				screen.getByText("Oops! Something went wrong"),
			).toBeInTheDocument();

			// Click retry button
			fireEvent.click(screen.getByRole("button", { name: "🔄 Try Again" }));

			// Rerender with new state
			rerender(
				<ErrorBoundary>
					<ThrowingComponent shouldThrow={false} />
				</ErrorBoundary>,
			);

			// Should show the non-error content once the retry delay elapses
			expect(await screen.findByText("No error")).toBeInTheDocument();
		});

		it("should open a prefilled issue from Report Problem", () => {
			const open = vi.spyOn(window, "open").mockReturnValue(null);
			render(
				<ErrorBoundary>
					<ThrowingComponent />
				</ErrorBoundary>,
			);

			fireEvent.click(
				screen.getByRole("button", { name: "📝 Report Problem" }),
			);

			const url = new URL(String(open.mock.calls[0][0]));
			expect(url.origin + url.pathname).toBe(
				"https://github.com/jameswlane/devex/issues/new",
			);
			expect(url.searchParams.get("title")).toBe("Bug Report: Test error");
			expect(url.searchParams.get("body")).toContain(window.location.href);
			expect(url.searchParams.get("labels")).toBe("bug");
			open.mockRestore();
		});

		describe("in development mode", () => {
			beforeAll(() => {
				vi.stubEnv("NODE_ENV", "development");
			});

			afterAll(() => {
				vi.unstubAllEnvs();
			});

			it("should show technical details in development", () => {
				const testError = new Error("Test error");
				testError.stack = "Error: Test error\\n    at test.js:1:1";

				// Mock handleComponentError to return error with stack
				vi.mocked(handleComponentError).mockReturnValueOnce({
					hasError: true,
					error: testError,
					errorInfo: {},
				});

				render(
					<ErrorBoundary>
						<ThrowingComponent />
					</ErrorBoundary>,
				);

				expect(
					screen.getByText("🔧 Technical Details (Development)"),
				).toBeInTheDocument();

				// Click to expand details
				fireEvent.click(screen.getByText("🔧 Technical Details (Development)"));

				// Check that the error message is present (stack trace will vary)
				expect(screen.getByText(/Error: Test error/)).toBeInTheDocument();
			});
		});

		describe("in production mode", () => {
			beforeAll(() => {
				vi.stubEnv("NODE_ENV", "production");
			});

			afterAll(() => {
				vi.unstubAllEnvs();
			});

			it("should not show technical details in production", () => {
				const testError = new Error("Test error");
				testError.stack = "Error: Test error\\n    at test.js:1:1";

				vi.mocked(handleComponentError).mockReturnValueOnce({
					hasError: true,
					error: testError,
					errorInfo: {},
				});

				render(
					<ErrorBoundary>
						<ThrowingComponent />
					</ErrorBoundary>,
				);

				expect(screen.queryByText(/Technical Details/)).not.toBeInTheDocument();
			});
		});

		it("should reset error state when retry is clicked", async () => {
			const { rerender } = render(
				<ErrorBoundary>
					<ControllableComponent version={1} />
				</ErrorBoundary>,
			);

			// Error should be shown
			expect(
				screen.getByText("Oops! Something went wrong"),
			).toBeInTheDocument();

			// Click retry - this resets the error boundary state
			fireEvent.click(screen.getByRole("button", { name: "🔄 Try Again" }));

			// Rerender with version that doesn't throw
			rerender(
				<ErrorBoundary>
					<ControllableComponent version={2} />
				</ErrorBoundary>,
			);

			// Should show successful content after state change
			await waitFor(() => {
				expect(screen.getByText("Version 2 loaded")).toBeInTheDocument();
			});
		});
	});
});
