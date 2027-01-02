import { cleanup, render, screen, within } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, expect, it, vi } from "vitest";
import { AuthEnabled } from "./account";
import { clerkConfig } from "./auth.server";
import Page from "./page";
import { examples, snapshot, storageKey } from "./setups";

const session = vi.hoisted(() => ({ signedIn: false }));
vi.mock("@clerk/nextjs", () => ({
	Show: ({
		when,
		children,
		fallback,
	}: {
		when: string;
		children: ReactNode;
		fallback: ReactNode;
	}) => ((when === "signed-in") === session.signedIn ? children : fallback),
	UserButton: () => <button type="button">Account</button>,
}));

afterEach(() => {
	cleanup();
	vi.unstubAllEnvs();
	vi.restoreAllMocks();
	localStorage.clear();
});

it("enables sign-in only with both keys and never forwards the secret", () => {
	const warn = vi.spyOn(console, "warn").mockImplementation(() => {});
	vi.stubEnv("NEXT_PUBLIC_CLERK_PUBLISHABLE_KEY", undefined);
	vi.stubEnv("CLERK_SECRET_KEY", undefined);
	expect(clerkConfig()).toBeNull();
	expect(warn).not.toHaveBeenCalled();

	vi.stubEnv("CLERK_SECRET_KEY", "private-value");
	expect(clerkConfig()).toBeNull();
	expect(warn).toHaveBeenCalledWith(
		expect.stringContaining("Sign-in disabled"),
	);
	expect(warn.mock.calls.flat().join()).not.toContain("private-value");

	vi.stubEnv("NEXT_PUBLIC_CLERK_PUBLISHABLE_KEY", "public-value");
	expect(clerkConfig()).toEqual({
		publishableKey: "public-value",
		signInUrl: "/sign-in",
		signUpUrl: "/sign-up",
	});
	vi.stubEnv("CLERK_SECRET_KEY", "");
	expect(clerkConfig()).toBeNull();
});

it("opens the local editor without an account control when auth is off", () => {
	render(<Page />);
	const header = within(screen.getByRole("banner"));
	expect(header.queryByRole("link", { name: "Sign in" })).toBeNull();
	expect(header.queryByRole("button", { name: "Account" })).toBeNull();
	expect(screen.getByRole("button", { name: "Add app" })).toBeTruthy();
});

it("switches the header account control without changing saved setups", () => {
	const saved = snapshot([examples[1]]);
	localStorage.setItem(storageKey, saved);
	const editor = () => (
		<AuthEnabled value={true}>
			<Page />
		</AuthEnabled>
	);
	const { rerender } = render(editor());
	const header = within(screen.getByRole("banner"));
	const signIn = () => header.queryByRole("link", { name: "Sign in" });
	expect(signIn()?.getAttribute("href")).toBe("/sign-in");

	session.signedIn = true;
	rerender(editor());
	expect(signIn()).toBeNull();
	expect(header.getByRole("button", { name: "Account" })).toBeTruthy();
	expect(localStorage.getItem(storageKey)).toBe(saved);

	session.signedIn = false;
	rerender(editor());
	expect(signIn()).toBeTruthy();
	expect(localStorage.getItem(storageKey)).toBe(saved);
});
