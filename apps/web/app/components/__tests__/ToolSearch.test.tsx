/**
 * @vitest-environment jsdom
 */

import {
	act,
	fireEvent,
	render,
	screen,
	waitFor,
	within,
} from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ToolSearch } from "../ToolSearch";

// Mock the error handling utilities
vi.mock("../../utils/error-handling", () => ({
	formatErrorMessage: vi.fn((error) => error?.message || "Unknown error"),
	logError: vi.fn(),
	withRetry: vi.fn(async (operation) => await operation()),
	NetworkError: vi.fn().mockImplementation(function (message) {
		this.message = message;
		this.name = "NetworkError";
	}),
}));

// fetch is replaced with a vi.fn() in vi.setup.js
const mockFetch = vi.mocked(fetch);

function jsonResponse(body: unknown): Response {
	// Only the members ToolSearch reads are needed
	return {
		ok: true,
		status: 200,
		statusText: "OK",
		json: async () => body,
	} as Response;
}

const mockMetadata = {
	categories: ["Development", "Database", "Plugin"],
	stats: {
		total: {
			applications: 7,
			plugins: 3,
			configs: 0,
			stacks: 0,
			all: 10,
		},
		platforms: {
			linux: 8,
			macos: 6,
			windows: 4,
		},
	},
};

const mockToolsResponse = {
	tools: [
		{
			name: "Test App 1",
			description: "First test application for development",
			category: "Development",
			type: "application",
			official: true,
			default: false,
			platforms: {
				install: [
					{
						provider: "apt",
						platforms: ["linux"],
						official: true,
						apt: { packages: ["test1"] },
					},
				],
			},
			tags: ["Development", "test"],
		},
		{
			name: "Test Plugin 1",
			description: "First test plugin",
			category: "Plugin",
			type: "plugin",
			official: true,
			default: false,
			platforms: {
				install: [
					{
						provider: "devex",
						platforms: ["linux", "macos", "windows"],
						official: true,
						devex: { packages: ["test-plugin-1"] },
					},
				],
			},
			tags: ["Plugin", "test"],
			pluginType: "utility",
		},
	],
	pagination: {
		page: 1,
		limit: 24,
		total: 2,
		totalPages: 1,
		hasNext: false,
		hasPrev: false,
	},
	stats: {
		total: 10,
		filtered: 2,
		applications: 1,
		plugins: 1,
	},
};

// Route mocked fetch calls by URL so the metadata and tools requests can be
// controlled independently of the order the component issues them in.
const metadataHandler = vi.fn(
	async (): Promise<Response> => jsonResponse(mockMetadata),
);
const toolsHandler = vi.fn(
	async (_url: string): Promise<Response> => jsonResponse(mockToolsResponse),
);

// Typing advances the fake clock, as waiting does.
const setupUser = () =>
	userEvent.setup({ advanceTimers: (ms) => vi.advanceTimersByTime(ms) });

describe("ToolSearch", () => {
	beforeEach(() => {
		// ToolSearch searches 300 ms after the last key. With a fake clock, no
		// spec depends on how fast this machine is. Testing Library advances the
		// clock while it waits, but looks for Jest's to do so.
		vi.useFakeTimers();
		vi.stubGlobal("jest", {
			advanceTimersByTime: (ms: number) => vi.advanceTimersByTime(ms),
		});
		metadataHandler.mockImplementation(async () => jsonResponse(mockMetadata));
		toolsHandler.mockImplementation(async () =>
			jsonResponse(mockToolsResponse),
		);
		mockFetch.mockImplementation(async (input) => {
			const url = String(input);
			return url === "/api/tools/metadata"
				? metadataHandler()
				: toolsHandler(url);
		});
	});

	afterEach(() => {
		vi.useRealTimers();
		vi.unstubAllGlobals();
		vi.clearAllMocks();
	});

	describe("Component Loading", () => {
		it("should render loading state initially", async () => {
			render(<ToolSearch />);

			expect(screen.getByText("Loading tools...")).toBeInTheDocument();
			expect(screen.getByText("Loading...")).toBeInTheDocument();

			// Let the pending fetches settle inside act()
			expect(await screen.findByText("Test App 1")).toBeInTheDocument();
		});

		it("should render tools after loading", async () => {
			render(<ToolSearch />);

			await waitFor(() => {
				expect(screen.getByText("Test App 1")).toBeInTheDocument();
				expect(screen.getByText("Test Plugin 1")).toBeInTheDocument();
			});

			expect(
				screen.getByText("2 of 10 tools • 7 apps • 3 plugins"),
			).toBeInTheDocument();
		});

		it("should make correct API calls on mount", async () => {
			render(<ToolSearch />);

			await waitFor(() => {
				expect(mockFetch).toHaveBeenCalledWith("/api/tools/metadata");
				expect(mockFetch).toHaveBeenCalledWith("/api/tools?page=1&limit=24");
			});
		});
	});

	describe("Error Handling", () => {
		it("should display error when metadata fetch fails", async () => {
			metadataHandler.mockRejectedValueOnce(new Error("Metadata failed"));

			render(<ToolSearch />);

			await waitFor(() => {
				expect(screen.getByText("Error Loading Tools")).toBeInTheDocument();
				expect(screen.getByText("Metadata failed")).toBeInTheDocument();
				expect(
					screen.getByRole("button", { name: "Try Again" }),
				).toBeInTheDocument();
			});
		});

		it("should display error when tools fetch fails", async () => {
			toolsHandler.mockRejectedValueOnce(new Error("Tools failed"));

			render(<ToolSearch />);

			await waitFor(() => {
				expect(screen.getByText("Error Loading Tools")).toBeInTheDocument();
				expect(screen.getByText("Tools failed")).toBeInTheDocument();
			});
		});

		it("should handle retry functionality", async () => {
			toolsHandler.mockRejectedValueOnce(new Error("First attempt failed"));

			render(<ToolSearch />);

			await waitFor(() => {
				expect(screen.getByText("Error Loading Tools")).toBeInTheDocument();
			});

			// Click retry button
			fireEvent.click(screen.getByRole("button", { name: "Try Again" }));

			await waitFor(() => {
				expect(screen.getByText("Test App 1")).toBeInTheDocument();
			});
		});

		it("should reload metadata on retry when it failed to load", async () => {
			metadataHandler.mockRejectedValueOnce(new Error("Metadata failed"));
			render(<ToolSearch />);
			await screen.findByText("Metadata failed");

			fireEvent.click(screen.getByRole("button", { name: "Try Again" }));

			expect(
				await screen.findByRole("option", { name: "Database" }),
			).toBeInTheDocument();
			expect(
				await screen.findByText(/2 of 10 tools • 7 apps • 3 plugins/),
			).toBeInTheDocument();
		});

		it("should report an HTTP error status", async () => {
			toolsHandler.mockImplementation(
				async () =>
					({
						ok: false,
						status: 503,
						statusText: "Service Unavailable",
					}) as Response,
			);

			render(<ToolSearch />);

			expect(
				await screen.findByText(
					"Failed to fetch tools: 503 Service Unavailable",
				),
			).toBeInTheDocument();
		});
	});

	describe("Overlapping requests", () => {
		// Holds the unfiltered response until the test releases it, so it lands
		// after the response for the newer search.
		async function searchWhileFirstRequestIsPending() {
			const user = setupUser();
			let settle: { resolve: () => void; reject: () => void } | undefined;
			toolsHandler.mockImplementation((url) =>
				url.includes("search=")
					? Promise.resolve(
							jsonResponse({
								...mockToolsResponse,
								tools: [{ ...mockToolsResponse.tools[0], name: "New result" }],
							}),
						)
					: new Promise((resolve, reject) => {
							settle = {
								resolve: () => resolve(jsonResponse(mockToolsResponse)),
								reject: () => reject(new Error("Old request failed")),
							};
						}),
			);
			render(<ToolSearch />);
			await user.type(screen.getByRole("textbox"), "new");
			await screen.findByText("New result");
			if (!settle) throw new Error("The first request never started");
			return settle;
		}

		it("should ignore an older response that arrives late", async () => {
			const first = await searchWhileFirstRequestIsPending();

			await act(async () => first.resolve());

			expect(screen.getByText("New result")).toBeInTheDocument();
			expect(screen.queryByText("Test App 1")).not.toBeInTheDocument();
		});

		it("should ignore an older request that fails late", async () => {
			const first = await searchWhileFirstRequestIsPending();

			await act(async () => first.reject());

			expect(screen.getByText("New result")).toBeInTheDocument();
			expect(screen.queryByText("Error Loading Tools")).not.toBeInTheDocument();
		});

		it("should ignore an older metadata load that fails after a retry", async () => {
			let failFirstLoad = () => {};
			metadataHandler.mockImplementationOnce(
				() =>
					new Promise((_, reject) => {
						failFirstLoad = () => reject(new Error("Old metadata failed"));
					}),
			);
			toolsHandler.mockRejectedValueOnce(new Error("Tools failed"));
			render(<ToolSearch />);
			fireEvent.click(await screen.findByRole("button", { name: "Try Again" }));
			await screen.findByText(/2 of 10 tools/);

			await act(async () => failFirstLoad());

			expect(screen.getByText("Test App 1")).toBeInTheDocument();
			expect(screen.queryByText("Error Loading Tools")).not.toBeInTheDocument();
		});
	});

	describe("Search Functionality", () => {
		it("should trigger search when typing in search input", async () => {
			const user = setupUser();
			render(<ToolSearch />);

			await waitFor(() => {
				expect(screen.getByText("Test App 1")).toBeInTheDocument();
			});

			// Clear previous fetch calls
			mockFetch.mockClear();

			const searchInput = screen.getByPlaceholderText(
				"Search tools, descriptions, or tags...",
			);
			await user.type(searchInput, "development");

			await waitFor(() => {
				expect(mockFetch).toHaveBeenCalledWith(
					"/api/tools?page=1&limit=24&search=development",
				);
			});
		});

		it("should reset page when search term changes", async () => {
			const user = setupUser();
			render(<ToolSearch />);

			await waitFor(() => {
				expect(screen.getByText("Test App 1")).toBeInTheDocument();
			});

			mockFetch.mockClear();

			const searchInput = screen.getByPlaceholderText(
				"Search tools, descriptions, or tags...",
			);
			await user.type(searchInput, "test");

			await waitFor(() => {
				expect(mockFetch).toHaveBeenCalledWith(
					"/api/tools?page=1&limit=24&search=test",
				);
			});
		});
	});

	it("should find a search result on a machine that is busy for over a second", async () => {
		const user = setupUser();
		render(<ToolSearch />);
		await screen.findByText("Test App 1");
		toolsHandler.mockImplementation(() => {
			// Blocks this thread, as a machine without a free CPU would
			Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, 1100);
			return Promise.resolve(
				jsonResponse({
					...mockToolsResponse,
					tools: [{ ...mockToolsResponse.tools[0], name: "Late result" }],
				}),
			);
		});

		await user.type(screen.getByRole("textbox"), "late");

		expect(await screen.findByText("Late result")).toBeInTheDocument();
	});

	describe("Filter Functionality", () => {
		beforeEach(async () => {
			render(<ToolSearch />);
			await waitFor(() => {
				expect(screen.getByText("Test App 1")).toBeInTheDocument();
			});
			mockFetch.mockClear();
		});

		it("should filter by category", async () => {
			const user = setupUser();

			const categorySelect = screen.getByLabelText("Category");
			await user.selectOptions(categorySelect, "Development");

			await waitFor(() => {
				expect(mockFetch).toHaveBeenCalledWith(
					"/api/tools?page=1&limit=24&category=Development",
				);
			});
		});

		it("should filter by platform", async () => {
			const user = setupUser();

			const platformSelect = screen.getByLabelText("Platform");
			await user.selectOptions(platformSelect, "linux");

			await waitFor(() => {
				expect(mockFetch).toHaveBeenCalledWith(
					"/api/tools?page=1&limit=24&platform=linux",
				);
			});
		});

		it("should filter by type", async () => {
			const user = setupUser();

			const typeSelect = screen.getByLabelText("Type");
			await user.selectOptions(typeSelect, "plugin");

			await waitFor(() => {
				expect(mockFetch).toHaveBeenCalledWith(
					"/api/tools?page=1&limit=24&type=plugin",
				);
			});
		});

		it("should combine multiple filters", async () => {
			const user = setupUser();

			const searchInput = screen.getByPlaceholderText(
				"Search tools, descriptions, or tags...",
			);
			const categorySelect = screen.getByLabelText("Category");
			const platformSelect = screen.getByLabelText("Platform");

			await user.type(searchInput, "test");
			await user.selectOptions(categorySelect, "Development");
			// The filters are disabled while the tools load
			await waitFor(() => expect(platformSelect).toBeEnabled());
			await user.selectOptions(platformSelect, "linux");

			await waitFor(() => {
				expect(mockFetch).toHaveBeenCalledWith(
					"/api/tools?page=1&limit=24&search=test&category=Development&platform=linux",
				);
			});
		});
	});

	describe("Pagination", () => {
		it("should display pagination when multiple pages exist", async () => {
			const multiPageResponse = {
				...mockToolsResponse,
				pagination: {
					page: 1,
					limit: 24,
					total: 50,
					totalPages: 3,
					hasNext: true,
					hasPrev: false,
				},
			};

			toolsHandler.mockImplementation(async () =>
				jsonResponse(multiPageResponse),
			);

			render(<ToolSearch />);

			await waitFor(() => {
				expect(screen.getByText("Page 1 of 3 (50 total)")).toBeInTheDocument();
				expect(
					screen.getByRole("button", { name: "Next" }),
				).toBeInTheDocument();
				expect(screen.getByRole("button", { name: "Previous" })).toBeDisabled();
			});
		});

		it("should navigate to next page", async () => {
			const multiPageResponse = {
				...mockToolsResponse,
				pagination: {
					page: 1,
					limit: 24,
					total: 50,
					totalPages: 3,
					hasNext: true,
					hasPrev: false,
				},
			};

			toolsHandler.mockImplementation(async () =>
				jsonResponse(multiPageResponse),
			);

			render(<ToolSearch />);

			await waitFor(() => {
				expect(screen.getByText("Page 1 of 3 (50 total)")).toBeInTheDocument();
			});

			mockFetch.mockClear();
			toolsHandler.mockImplementation(async () =>
				jsonResponse({
					...multiPageResponse,
					pagination: {
						...multiPageResponse.pagination,
						page: 2,
						hasPrev: true,
					},
				}),
			);

			fireEvent.click(screen.getByRole("button", { name: "Next" }));

			await waitFor(() => {
				expect(mockFetch).toHaveBeenCalledWith("/api/tools?page=2&limit=24");
			});
		});

		it("should go back a page, and to page 1 when a filter changes", async () => {
			toolsHandler.mockImplementation(async (url) => {
				const page = Number(new URL(url, "http://x").searchParams.get("page"));
				return jsonResponse({
					...mockToolsResponse,
					pagination: {
						page,
						limit: 24,
						total: 72,
						totalPages: 3,
						hasNext: page < 3,
						hasPrev: page > 1,
					},
				});
			});
			render(<ToolSearch />);
			const goTo = async (button: string, page: number) => {
				fireEvent.click(await screen.findByRole("button", { name: button }));
				await screen.findByText(`Page ${page} of 3 (72 total)`);
			};
			await goTo("Next", 2);
			await goTo("Next", 3);
			await goTo("Previous", 2);

			fireEvent.change(screen.getByLabelText("Platform"), {
				target: { value: "linux" },
			});

			await screen.findByText("Page 1 of 3 (72 total)");
			expect(toolsHandler).toHaveBeenLastCalledWith(
				"/api/tools?page=1&limit=24&platform=linux",
			);
		});
	});

	describe("Tool Display", () => {
		beforeEach(async () => {
			render(<ToolSearch />);
			await waitFor(() => {
				expect(screen.getByText("Test App 1")).toBeInTheDocument();
			});
		});

		// Both mock tools are official, support Linux and show an install hint,
		// so scope assertions to a single tool card.
		function getToolCard(name: string): HTMLElement {
			const card = screen
				.getByRole("heading", { name })
				.closest<HTMLElement>(".shadow-md");
			if (!card) throw new Error(`No card found for ${name}`);
			return card;
		}

		it("should display tool information correctly", () => {
			const card = within(getToolCard("Test App 1"));
			expect(
				card.getByText("First test application for development"),
			).toBeInTheDocument();
			expect(card.getByText("Development")).toBeInTheDocument();
			expect(card.getByText("Official")).toBeInTheDocument();
			expect(card.getByText("application")).toBeInTheDocument();
		});

		it("should display platform badges", () => {
			const appCard = within(getToolCard("Test App 1"));
			expect(appCard.getByText("Linux")).toBeInTheDocument();
			expect(appCard.queryByText("macOS")).not.toBeInTheDocument();

			const pluginCard = within(getToolCard("Test Plugin 1"));
			expect(pluginCard.getByText("Linux")).toBeInTheDocument();
			expect(pluginCard.getByText("macOS")).toBeInTheDocument();
			expect(pluginCard.getByText("Windows")).toBeInTheDocument();
		});

		it("should show every platform for a tool defined only for all platforms", async () => {
			toolsHandler.mockImplementation(async () =>
				jsonResponse({
					...mockToolsResponse,
					tools: [
						{
							name: "MySQL",
							description: "Relational database",
							category: "Database",
							type: "application",
							official: true,
							default: false,
							platforms: {
								install: [
									{
										provider: "docker",
										official: true,
										docker: { packages: ["mysql:8"] },
									},
								],
							},
							tags: ["database"],
						},
					],
				}),
			);
			const user = setupUser();
			await user.type(
				screen.getByPlaceholderText("Search tools, descriptions, or tags..."),
				"mysql",
			);
			await waitFor(() => {
				expect(screen.getByText("MySQL")).toBeInTheDocument();
			});

			const card = within(getToolCard("MySQL"));
			expect(card.getByText("Linux")).toBeInTheDocument();
			expect(card.getByText("macOS")).toBeInTheDocument();
			expect(card.getByText("Windows")).toBeInTheDocument();
			expect(card.getByText("Install via:")).toBeInTheDocument();
			expect(card.getByText("docker")).toBeInTheDocument();
		});

		it("should display install commands", () => {
			const appCard = within(getToolCard("Test App 1"));
			expect(appCard.getByText("Install via:")).toBeInTheDocument();
			expect(appCard.getByText("apt")).toBeInTheDocument();
			expect(
				within(getToolCard("Test Plugin 1")).getByText(
					"devex plugin install Test Plugin 1",
				),
			).toBeInTheDocument();
		});

		it("should show no results message when no tools match", async () => {
			toolsHandler.mockImplementation(async () =>
				jsonResponse({
					...mockToolsResponse,
					tools: [],
					pagination: { ...mockToolsResponse.pagination, total: 0 },
				}),
			);

			const user = setupUser();
			const searchInput = screen.getByPlaceholderText(
				"Search tools, descriptions, or tags...",
			);
			await user.type(searchInput, "nonexistent");

			await waitFor(() => {
				expect(
					screen.getByText("No tools found matching your filters."),
				).toBeInTheDocument();
				expect(
					screen.getByText("Try adjusting your search or filter criteria."),
				).toBeInTheDocument();
			});
		});
	});

	describe("Accessibility", () => {
		it("should have proper ARIA labels on form controls", async () => {
			render(<ToolSearch />);

			await waitFor(() => {
				expect(screen.getByText("Test App 1")).toBeInTheDocument();
			});

			expect(screen.getByLabelText("Type")).toBeInTheDocument();
			expect(screen.getByLabelText("Category")).toBeInTheDocument();
			expect(screen.getByLabelText("Platform")).toBeInTheDocument();
		});

		it("should disable form controls during loading", () => {
			toolsHandler.mockImplementation(() => new Promise(() => {})); // Never resolves

			render(<ToolSearch />);

			expect(screen.getByLabelText("Type")).toBeDisabled();
			expect(screen.getByLabelText("Category")).toBeDisabled();
			expect(screen.getByLabelText("Platform")).toBeDisabled();
		});
	});
});
