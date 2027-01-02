import { clerkMiddleware } from "@clerk/nextjs/server";
import {
	type NextFetchEvent,
	type NextRequest,
	NextResponse,
} from "next/server";
import { clerkConfig } from "./app/auth.server";

export default function proxy(request: NextRequest, event: NextFetchEvent) {
	// Uptime checks must get a plain answer, never a Clerk session redirect.
	if (request.nextUrl.pathname === "/api/health") return NextResponse.next();
	const options = clerkConfig();
	if (!options) return NextResponse.next();
	return clerkMiddleware(options)(request, event);
}

export const config = {
	matcher: [
		"/((?!_next|[^?]*\\.(?:html?|css|js(?!on)|jpe?g|webp|png|gif|svg|ttf|woff2?|ico|csv|docx?|xlsx?|zip|webmanifest)).*)",
		"/(api|trpc)(.*)",
		"/__clerk/(.*)",
	],
};
