// @vitest-environment node
import { NextRequest } from "next/server";
import { renderToStaticMarkup } from "react-dom/server";
import { beforeEach, expect, it, vi } from "vitest";

const clerk = vi.hoisted(() => ({ handled: vi.fn() }));
vi.mock("@clerk/nextjs/server", () => ({
	clerkMiddleware: () => clerk.handled,
}));
vi.mock("@clerk/nextjs", () => ({
	ClerkProvider: ({ children }: { children: React.ReactNode }) => (
		<div id="clerk">{children}</div>
	),
}));

function keys(publishable?: string, secret?: string) {
	vi.stubEnv("NEXT_PUBLIC_CLERK_PUBLISHABLE_KEY", publishable);
	vi.stubEnv("CLERK_SECRET_KEY", secret);
}

async function visit(path: string) {
	const { default: proxy } = await import("../proxy");
	clerk.handled.mockClear();
	await proxy(new NextRequest(`http://localhost${path}`), {} as never);
	return clerk.handled.mock.calls.length > 0;
}

async function page() {
	const { default: Layout } = await import("./layout");
	return renderToStaticMarkup(<Layout>editor</Layout>);
}

async function authPage() {
	const { default: AuthLayout } = await import("./(auth)/layout");
	return renderToStaticMarkup(<AuthLayout>form</AuthLayout>);
}

beforeEach(() => {
	vi.resetModules();
	vi.unstubAllEnvs();
	vi.restoreAllMocks();
});

it.each([
	["no keys", undefined, undefined, 0],
	["only the publishable key", "public-value", undefined, 1],
	["only the secret key", undefined, "private-value", 1],
])(
	"keeps Clerk out of every layer with %s",
	async (_, pub, secret, warnings) => {
		const warn = vi.spyOn(console, "warn").mockReturnValue(undefined);
		keys(pub, secret);
		expect(await visit("/")).toBe(false);
		expect(await page()).not.toContain('id="clerk"');
		await expect(authPage()).rejects.toThrow("404");
		expect(warn).toHaveBeenCalledTimes(warnings);
		expect(warn.mock.calls.flat().join()).not.toMatch(
			/public-value|private-value/,
		);
	},
);

it("turns Clerk on with both keys, except for the health check", async () => {
	keys("public-value", "private-value");
	expect(await visit("/")).toBe(true);
	expect(await visit("/api/health")).toBe(false);
	const rendered = await page();
	expect(rendered).toContain('id="clerk"');
	expect(rendered).not.toContain("private-value");
	expect(await authPage()).toContain("form");
});
