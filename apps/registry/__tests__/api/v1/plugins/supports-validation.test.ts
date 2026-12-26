import { NextRequest } from "next/server";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { db, statements } from "@/__tests__/database";
import { PUT } from "@/app/api/v1/plugins/[id]/route";
import { POST } from "@/app/api/v1/plugins/route";

const ADMIN_KEY = "test-admin-secret";

function makeRequest(path: string, method: "POST" | "PUT", body: unknown) {
	return new NextRequest(`http://localhost${path}`, {
		method,
		headers: {
			"content-type": "application/json",
			authorization: `Bearer ${ADMIN_KEY}`,
		},
		body: JSON.stringify(body),
	});
}

function routeParams(id: string) {
	return { params: Promise.resolve({ id }) };
}

describe("POST and PUT plugin supports validation (Postgres)", () => {
	beforeEach(() => {
		vi.stubEnv("REGISTRY_ADMIN_API_KEY", ADMIN_KEY);
	});

	afterEach(() => {
		vi.unstubAllEnvs();
	});

	describe("POST /api/v1/plugins", () => {
		it.each([
			["string", "tools", "supports", "tools"],
			["boolean false", false, "supports", undefined],
			["empty string", "", "supports", undefined],
			["number zero", 0, "supports", undefined],
			["array", ["tools"], "supports", "tools"],
			[
				"string categories",
				{ categories: "tools" },
				"supports.categories",
				"tools",
			],
			[
				"non-string category entry",
				{ categories: ["editor", 5] },
				"supports.categories",
				"editor",
			],
			["string desktops", { desktops: "gnome" }, "supports.desktops", "gnome"],
			[
				"boolean distributions",
				{ distributions: true },
				"supports.distributions",
				undefined,
			],
		])(
			"rejects %s with 400 and does not write to the database",
			async (_label, supports, expectedField, submittedValue) => {
				statements.length = 0;

				const response = await POST(
					makeRequest("/api/v1/plugins", "POST", {
						name: "tool-invalid",
						description: "Invalid supports",
						type: "tool",
						supports,
					}),
				);
				const body = await response.json();

				expect(response.status).toBe(400);
				expect(body.error.message).toContain(expectedField);
				if (submittedValue) {
					expect(body.error.message).not.toContain(submittedValue);
				}
				expect(statements).toHaveLength(0);
				expect(await db.orm.public.Plugin.all()).toHaveLength(0);
			},
		);

		it("stores valid supports with string lists and free-form boolean keys", async () => {
			const supports = {
				categories: ["editor", "dev"],
				desktops: ["gnome"],
				distributions: ["ubuntu", "debian"],
				install: true,
			};

			const response = await POST(
				makeRequest("/api/v1/plugins", "POST", {
					name: "tool-valid",
					description: "Valid supports",
					type: "tool",
					supports,
				}),
			);

			expect(response.status).toBe(200);
			const saved = await db.orm.public.Plugin.where({
				name: "tool-valid",
			}).first();
			expect(saved?.supports).toEqual(supports);
		});

		it("stores an empty object when supports is missing or null", async () => {
			const missingRes = await POST(
				makeRequest("/api/v1/plugins", "POST", {
					name: "tool-missing-supports",
					description: "Missing supports",
					type: "tool",
				}),
			);
			const nullRes = await POST(
				makeRequest("/api/v1/plugins", "POST", {
					name: "tool-null-supports",
					description: "Null supports",
					type: "tool",
					supports: null,
				}),
			);

			expect(missingRes.status).toBe(200);
			expect(nullRes.status).toBe(200);

			const missingPlugin = await db.orm.public.Plugin.where({
				name: "tool-missing-supports",
			}).first();
			const nullPlugin = await db.orm.public.Plugin.where({
				name: "tool-null-supports",
			}).first();
			expect(missingPlugin?.supports).toEqual({});
			expect(nullPlugin?.supports).toEqual({});
		});
	});

	describe("PUT /api/v1/plugins/[id]", () => {
		const initialSupports = { categories: ["tools"], install: true };

		beforeEach(async () => {
			await db.orm.public.Plugin.create({
				name: "tool-existing",
				description: "Existing plugin",
				type: "tool",
				supports: initialSupports,
			});
			statements.length = 0;
		});

		it.each([
			["string", "tools", "supports", "tools"],
			["boolean false", false, "supports", undefined],
			["empty string", "", "supports", undefined],
			["number zero", 0, "supports", undefined],
			["array", ["tools"], "supports", "tools"],
			[
				"string categories",
				{ categories: "tools" },
				"supports.categories",
				"tools",
			],
			["number desktops", { desktops: 42 }, "supports.desktops", "42"],
			[
				"non-string distribution entry",
				{ distributions: ["ubuntu", 1] },
				"supports.distributions",
				"ubuntu",
			],
		])(
			"rejects %s with 400 and leaves the database row unchanged",
			async (_label, supports, expectedField, submittedValue) => {
				const response = await PUT(
					makeRequest("/api/v1/plugins/tool-existing", "PUT", {
						description: "Should not apply",
						supports,
					}),
					routeParams("tool-existing"),
				);
				const body = await response.json();

				expect(response.status).toBe(400);
				expect(body.error.message).toContain(expectedField);
				if (submittedValue) {
					expect(body.error.message).not.toContain(submittedValue);
				}
				expect(statements).toHaveLength(0);

				const row = await db.orm.public.Plugin.where({
					name: "tool-existing",
				}).first();
				expect(row?.description).toBe("Existing plugin");
				expect(row?.supports).toEqual(initialSupports);
			},
		);

		it("updates supports when valid", async () => {
			const nextSupports = {
				categories: ["editor"],
				desktops: ["xfce"],
				distributions: ["fedora"],
				install: false,
			};

			const response = await PUT(
				makeRequest("/api/v1/plugins/tool-existing", "PUT", {
					supports: nextSupports,
				}),
				routeParams("tool-existing"),
			);

			expect(response.status).toBe(200);
			const row = await db.orm.public.Plugin.where({
				name: "tool-existing",
			}).first();
			expect(row?.supports).toEqual(nextSupports);
		});

		it("leaves supports unchanged when missing or null", async () => {
			const missingRes = await PUT(
				makeRequest("/api/v1/plugins/tool-existing", "PUT", {
					description: "Updated without supports",
				}),
				routeParams("tool-existing"),
			);
			expect(missingRes.status).toBe(200);

			let row = await db.orm.public.Plugin.where({
				name: "tool-existing",
			}).first();
			expect(row?.description).toBe("Updated without supports");
			expect(row?.supports).toEqual(initialSupports);

			const nullRes = await PUT(
				makeRequest("/api/v1/plugins/tool-existing", "PUT", {
					description: "Updated with null supports",
					supports: null,
				}),
				routeParams("tool-existing"),
			);
			expect(nullRes.status).toBe(200);

			row = await db.orm.public.Plugin.where({
				name: "tool-existing",
			}).first();
			expect(row?.description).toBe("Updated with null supports");
			expect(row?.supports).toEqual(initialSupports);
		});
	});
});
