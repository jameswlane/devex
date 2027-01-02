"use client";

import { Show, UserButton } from "@clerk/nextjs";
import Link from "next/link";
import { createContext, useContext } from "react";

export const AuthEnabled = createContext(false);

export function Account() {
	if (!useContext(AuthEnabled)) return null;
	return (
		<div className="account">
			<Show when="signed-in" fallback={<Link href="/sign-in">Sign in</Link>}>
				<UserButton />
			</Show>
		</div>
	);
}
