import { describe, expect, it } from "vitest";
import { apiVersionNumber, providerMetadata } from "./provider-metadata";

describe("apiVersionNumber", () => {
	it("returns the integer protocol version", () => {
		expect(apiVersionNumber("2")).toBe(2);
		expect(apiVersionNumber(" 2 ")).toBe(2);
	});

	it("returns null for missing, non-integer or unsafe values", () => {
		expect(apiVersionNumber(null)).toBeNull();
		expect(apiVersionNumber("v2")).toBeNull();
		expect(apiVersionNumber("10000000000000000000000")).toBeNull();
	});
});

describe("providerMetadata", () => {
	it("serves empty lists for rows recorded before provider metadata", () => {
		expect(providerMetadata({ apiVersion: "2" })).toEqual({
			api_version: 2,
			provides: [],
			roles: [],
			requires: [],
		});
	});
});
