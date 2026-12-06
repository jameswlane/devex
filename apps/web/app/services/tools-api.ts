import { ValidationError } from "../utils/error-handling";
import { validateAndSanitizeSearch } from "./search-sanitization";

// Tool type definition
export interface InstallOption {
	id?: string;
	provider: string;
	platforms?: string[];
	official?: boolean;
	scope?: string;
	self_updating?: boolean;
	[key: string]: unknown;
}

export interface Tool {
	name: string;
	description: string;
	category: string;
	type: "application" | "plugin";
	official: boolean;
	default: boolean;
	platforms: {
		install?: InstallOption[];
		[key: string]: unknown;
	};
	tags: string[];
	desktopEnvironments?: string[];
	// Plugin-specific fields
	pluginType?: string;
	priority?: number;
	supports?: Record<string, boolean>;
	status?: string;
}

export type Platform = "linux" | "macos" | "windows";

export const PLATFORMS: readonly Platform[] = ["linux", "macos", "windows"];

function osFamilyForSpec(spec: string): Platform | null {
	const withoutArch = spec.split("/")[0];
	const target = withoutArch.split("@")[0].trim().toLowerCase();
	if (!target) return null;
	if (target === "macos" || target === "darwin") return "macos";
	if (target === "windows") return "windows";
	return "linux";
}

function optionMatchesPlatform(
	option: InstallOption,
	platform: Platform,
): boolean {
	if (!Array.isArray(option.platforms) || option.platforms.length === 0) {
		return true;
	}
	return option.platforms.some((spec) => osFamilyForSpec(spec) === platform);
}

/**
 * Returns the first matching install option for a platform, or null when the
 * tool has no option targeting that OS family.
 */
export function getPlatformInfo(
	tool: Tool,
	platform: Platform,
): InstallOption | null {
	const options = tool.platforms?.install;
	if (!Array.isArray(options)) return null;
	return options.find((opt) => optionMatchesPlatform(opt, platform)) ?? null;
}

// Configuration for API behavior
export const API_CONFIG = {
	DEFAULT_TOOLS_PER_PAGE: 24,
	MAX_TOOLS_PER_PAGE: 100,
	MIN_TOOLS_PER_PAGE: 1,
	MAX_SEARCH_LENGTH: 1000,
} as const;

export interface ToolsQuery {
	search?: string;
	category?: string;
	platform?: string;
	type?: string;
	page?: string;
	limit?: string;
}

export interface ToolsResponse {
	tools: Tool[];
	pagination: {
		page: number;
		limit: number;
		total: number;
		totalPages: number;
		hasNext: boolean;
		hasPrev: boolean;
	};
	stats: {
		total: number;
		filtered: number;
		applications: number;
		plugins: number;
	};
	warnings?: string[];
}

export interface ValidationResult {
	page: number;
	limit: number;
	searchTerm: string | null;
	warnings: string[];
}

/**
 * Service class for handling tools API business logic
 */
export class ToolsService {
	private tools: Tool[];

	constructor(tools: Tool[]) {
		this.tools = tools;
	}

	/**
	 * Validates and normalizes query parameters
	 */
	validateQuery(query: ToolsQuery): ValidationResult {
		const warnings: string[] = [];

		// Validate pagination parameters
		const pageNum = parseInt(query.page || "1", 10);
		const limitNum = parseInt(
			query.limit || API_CONFIG.DEFAULT_TOOLS_PER_PAGE.toString(),
			10,
		);

		if (Number.isNaN(pageNum) || pageNum < 1) {
			throw new ValidationError("Page must be a positive integer", {
				page: query.page,
			});
		}

		if (
			Number.isNaN(limitNum) ||
			limitNum < API_CONFIG.MIN_TOOLS_PER_PAGE ||
			limitNum > API_CONFIG.MAX_TOOLS_PER_PAGE
		) {
			throw new ValidationError(
				`Limit must be between ${API_CONFIG.MIN_TOOLS_PER_PAGE} and ${API_CONFIG.MAX_TOOLS_PER_PAGE}`,
				{
					limit: query.limit,
				},
			);
		}

		// Validate filter parameters
		if (query.type && !["all", "application", "plugin"].includes(query.type)) {
			throw new ValidationError("Invalid type filter", {
				type: query.type,
				allowedValues: ["all", "application", "plugin"],
			});
		}

		if (
			query.platform &&
			!["all", "linux", "macos", "windows"].includes(query.platform)
		) {
			throw new ValidationError("Invalid platform filter", {
				platform: query.platform,
				allowedValues: ["all", "linux", "macos", "windows"],
			});
		}

		// Validate and sanitize search term
		let searchTerm: string | null = null;
		if (query.search) {
			const searchValidation = validateAndSanitizeSearch(
				query.search,
				API_CONFIG.MAX_SEARCH_LENGTH,
			);

			if (!searchValidation.isValid) {
				throw new ValidationError("Invalid search term", {
					errors: searchValidation.errors,
					originalTerm: query.search,
				});
			}

			searchTerm = searchValidation.term || null;
			warnings.push(...searchValidation.warnings);
		}

		return {
			page: pageNum,
			limit: limitNum,
			searchTerm,
			warnings,
		};
	}

	/**
	 * Filters tools based on query parameters
	 */
	filterTools(query: ToolsQuery, validatedSearch: string | null): Tool[] {
		let filteredTools = this.tools;

		// Apply search filter
		if (validatedSearch) {
			// Case-insensitive match: the tool fields are lowercased, so the term must be too
			const term = validatedSearch.toLowerCase();
			filteredTools = filteredTools.filter(
				(tool) =>
					tool.name.toLowerCase().includes(term) ||
					tool.description.toLowerCase().includes(term) ||
					tool.tags.some((tag) => tag.toLowerCase().includes(term)),
			);
		}

		// Apply category filter
		if (query.category && query.category !== "all") {
			filteredTools = filteredTools.filter(
				(tool) => tool.category === query.category,
			);
		}

		// Apply platform filter
		if (query.platform && query.platform !== "all") {
			const platform = query.platform as Platform;
			filteredTools = filteredTools.filter(
				(tool) => getPlatformInfo(tool, platform) !== null,
			);
		}

		// Apply type filter
		if (query.type && query.type !== "all") {
			filteredTools = filteredTools.filter((tool) => tool.type === query.type);
		}

		return filteredTools;
	}

	/**
	 * Applies pagination to filtered results
	 */
	paginateResults(
		tools: Tool[],
		page: number,
		limit: number,
	): {
		paginatedTools: Tool[];
		totalPages: number;
	} {
		const startIndex = (page - 1) * limit;
		const endIndex = startIndex + limit;
		const paginatedTools = tools.slice(startIndex, endIndex);
		const totalPages = Math.ceil(tools.length / limit);

		return { paginatedTools, totalPages };
	}

	/**
	 * Generates comprehensive statistics
	 */
	generateStats(filteredTools: Tool[]): ToolsResponse["stats"] {
		return {
			total: this.tools.length,
			filtered: filteredTools.length,
			applications: this.tools.filter((t) => t.type === "application").length,
			plugins: this.tools.filter((t) => t.type === "plugin").length,
		};
	}

	/**
	 * Main method to process tools query and return formatted response
	 */
	processQuery(query: ToolsQuery): ToolsResponse {
		const validation = this.validateQuery(query);
		const { page, limit, searchTerm, warnings } = validation;

		// Filter tools
		const filteredTools = this.filterTools(query, searchTerm);

		// Apply pagination
		const { paginatedTools, totalPages } = this.paginateResults(
			filteredTools,
			page,
			limit,
		);

		// Generate response
		const response: ToolsResponse = {
			tools: paginatedTools,
			pagination: {
				page,
				limit,
				total: filteredTools.length,
				totalPages,
				hasNext: page < totalPages,
				hasPrev: page > 1,
			},
			stats: this.generateStats(filteredTools),
		};

		// Include warnings if any were generated
		if (warnings.length > 0) {
			response.warnings = warnings;
		}

		return response;
	}
}
