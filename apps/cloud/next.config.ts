import type { NextConfig } from "next";

const config: NextConfig = {
	devIndicators: false,
	// Keep Clerk's same-URL rewrite local when Next binds to 127.0.0.1 instead of localhost.
	skipProxyUrlNormalize: true,
};
export default config;
