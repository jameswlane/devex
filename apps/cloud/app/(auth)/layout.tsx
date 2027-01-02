import Link from "next/link";
import { notFound } from "next/navigation";
import type { ReactNode } from "react";
import { clerkConfig } from "../auth.server";

export default function AuthLayout({ children }: { children: ReactNode }) {
	if (!clerkConfig()) notFound();
	return (
		<main className="authPage">
			<Link href="/">Back to My setups</Link>
			{children}
			<p>Your setups stay in this browser, even when you sign in.</p>
		</main>
	);
}
