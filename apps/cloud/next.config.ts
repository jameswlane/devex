import type { NextConfig } from "next";

const config: NextConfig = {
	devIndicators: false,
	// Clerk's SDK reports usage by default when it runs with development keys.
	env: { NEXT_PUBLIC_CLERK_TELEMETRY_DISABLED: "1" },
	// Keep Clerk's same-URL rewrite local when Next binds to 127.0.0.1 instead of localhost.
	// Vercel doesn't have that mismatch, so it keeps the default.
	skipProxyUrlNormalize: !process.env.VERCEL,
};
export default config;
