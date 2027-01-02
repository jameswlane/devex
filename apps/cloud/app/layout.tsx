import "@fontsource/ibm-plex-sans/latin-400.css";
import "@fontsource/ibm-plex-sans/latin-500.css";
import "@fontsource/ibm-plex-sans/latin-600.css";
import "@fontsource/ibm-plex-mono/latin-400.css";
import "./workspace.css";
import { ClerkProvider } from "@clerk/nextjs";
import type { ReactNode } from "react";
import { AuthEnabled } from "./account";
import { clerkConfig } from "./auth.server";

// Evaluate the same runtime configuration as the proxy, even after a key change.
export const dynamic = "force-dynamic";

export const metadata = {
	title: "My setups · DevEx",
	description:
		"Build a DevEx setup for Ubuntu or Debian and export it as YAML.",
};
export default function Layout({ children }: { children: ReactNode }) {
	const options = clerkConfig();
	return (
		<html lang="en" suppressHydrationWarning>
			<head>
				<script>{`try { const theme=localStorage.getItem("devex.theme"); if(theme==="light"||theme==="dark") document.documentElement.dataset.theme=theme; } catch {}`}</script>
			</head>
			<body>
				{options ? (
					<ClerkProvider
						{...options}
						signInFallbackRedirectUrl="/"
						signUpFallbackRedirectUrl="/"
						afterSignOutUrl="/"
						appearance={{
							variables: {
								colorPrimary: "var(--accent)",
								colorPrimaryForeground: "var(--bg)",
								colorBackground: "var(--surface)",
								colorForeground: "var(--text)",
								colorNeutral: "var(--text)",
								colorMuted: "var(--bg)",
								colorMutedForeground: "var(--soft)",
								colorInput: "var(--bg)",
								colorInputForeground: "var(--text)",
								colorBorder: "var(--line)",
								colorDanger: "var(--danger)",
								borderRadius: "7px",
							},
						}}
					>
						<AuthEnabled value={true}>{children}</AuthEnabled>
					</ClerkProvider>
				) : (
					children
				)}
			</body>
		</html>
	);
}
