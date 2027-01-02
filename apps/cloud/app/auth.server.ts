let warned = false;

export function clerkConfig() {
	// Turbopack inlines NEXT_PUBLIC_* property access, even through local aliases.
	const publishableKey = Reflect.get(
		process.env,
		"NEXT_PUBLIC_CLERK_PUBLISHABLE_KEY",
	)?.trim();
	const hasSecret = Boolean(process.env.CLERK_SECRET_KEY?.trim());
	if (publishableKey && hasSecret) {
		return { publishableKey, signInUrl: "/sign-in", signUpUrl: "/sign-up" };
	}
	if (Boolean(publishableKey) !== hasSecret && !warned) {
		console.warn(
			"Sign-in disabled. Set both NEXT_PUBLIC_CLERK_PUBLISHABLE_KEY and CLERK_SECRET_KEY or leave both unset.",
		);
		warned = true;
	}
	return null;
}
