import { afterAll, afterEach, beforeEach, vi } from "vitest";

// Mock environment variables for testing
Object.assign(process.env, {
	NODE_ENV: "test",
	DATABASE_URL: "postgres://postgres@127.0.0.1:1/test",
	DATABASE_URL_POOLED: "",
	PRISMA_DATABASE_URL: "",
	NEXTAUTH_SECRET: "test-secret",
	NEXTAUTH_URL: "http://localhost:3000",
	// Empty, not deleted: dotenv never overrides a set variable, so a local
	// .env cannot point tests at a live Redis
	KV_REST_API_URL: "",
	KV_REST_API_TOKEN: "",
	UPSTASH_REDIS_REST_URL: "",
	UPSTASH_REDIS_REST_TOKEN: "",
	REDIS_URL: "",
});

// Suppress console output during tests unless it's an error
const originalConsole = console;
global.console = {
	...originalConsole,
	log: vi.fn(),
	debug: vi.fn(),
	info: vi.fn(),
	warn: vi.fn(),
	error: originalConsole.error, // Keep errors visible
};

// Reset all mocks before each test
beforeEach(() => {
	vi.clearAllMocks();
});

// Unmount React trees between tests (Testing Library only does this on its own
// when test globals are enabled)
if (typeof document !== "undefined") {
	await import("@testing-library/jest-dom/vitest");
	const { cleanup } = await import("@testing-library/react");
	afterEach(cleanup);
}

// Clean up any open handles after all tests
afterAll(() => {
	// Clear all timers
	vi.clearAllTimers();
	// Force exit if needed
	if (global.gc) {
		global.gc();
	}
});
