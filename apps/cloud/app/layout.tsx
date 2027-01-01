import "@fontsource/ibm-plex-sans/latin-400.css";
import "@fontsource/ibm-plex-sans/latin-500.css";
import "@fontsource/ibm-plex-sans/latin-600.css";
import "@fontsource/ibm-plex-mono/latin-400.css";
import "./workspace.css";
import type { ReactNode } from "react";
export const metadata = {
	title: "My setups · DevEx",
	description:
		"Build a DevEx setup for Ubuntu or Debian and export it as YAML.",
};
export default function Layout({ children }: { children: ReactNode }) {
	return (
		<html lang="en" suppressHydrationWarning>
			<head>
				<script>{`try { const theme=localStorage.getItem("devex.theme"); if(theme==="light"||theme==="dark") document.documentElement.dataset.theme=theme; } catch {}`}</script>
			</head>
			<body>{children}</body>
		</html>
	);
}
