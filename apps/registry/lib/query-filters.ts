import {
	type ModelAccessor,
	type ModelCallbackTools,
	or,
} from "@prisma/orm-postgres/orm-client";
import type { Contract } from "../prisma/contract/contract";

type Plugin = ModelAccessor<Contract, "Plugin", "public">;
type Application = ModelAccessor<Contract, "Application", "public">;
type Functions = ModelCallbackTools<Contract, "Plugin", "public">["fns"];
type Text =
	| Plugin["name" | "description" | "shortName" | "status" | "type"]
	| Application["category"];

// Match values literally and case-insensitively. Only the operator and
// delimiters are SQL; every value, including each JSON path component, is a
// bound parameter.
export function contains(fns: Functions, field: Text, value: string) {
	const escaped = value.replace(/[\\%_]/g, "\\$&");
	return fns.raw`${field} ILIKE '%' || ${escaped} || '%'`.returns("pg/bool@1");
}
export function equals(fns: Functions, field: Text, value: string) {
	return fns.raw`LOWER(${field}) = LOWER(${value})`.returns("pg/bool@1");
}
export function has(
	fns: Functions,
	field: Plugin["platforms"] | Application["tags"],
	value: string,
) {
	return fns.raw`${field} @> ARRAY[${value}]`.returns("pg/bool@1");
}
export function hasKey(fns: Functions, field: Plugin["supports"], key: string) {
	return fns.raw`(${field} #> ARRAY[${key}]::text[]) IS NOT NULL`.returns(
		"pg/bool@1",
	);
}
export function arrayContains(
	fns: Functions,
	field: Plugin["supports"],
	key: string,
	value: string,
) {
	return fns.raw`((${field} #> ARRAY[${key}]::text[]) @> ${JSON.stringify([value])}::jsonb AND jsonb_typeof(${field} #> ARRAY[${key}]::text[]) = 'array')`.returns(
		"pg/bool@1",
	);
}
export function applicationPlatform(platform: string) {
	return (
		a: Application,
		{ fns }: ModelCallbackTools<Contract, "Application", "public">,
	) => {
		switch (platform) {
			case "linux":
				return a.supportsLinux.eq(true);
			case "macos":
				return a.supportsMacOS.eq(true);
			case "windows":
				return a.supportsWindows.eq(true);
			default:
				return fns.raw`(${a.platforms} #> ARRAY[${platform}]::text[]) <> 'null'::jsonb`.returns(
					"pg/bool@1",
				);
		}
	};
}
export function applicationSearch(search: string) {
	return (
		a: Application,
		{ fns }: ModelCallbackTools<Contract, "Application", "public">,
	) =>
		or(
			contains(fns, a.name, search),
			contains(fns, a.description, search),
			has(fns, a.tags, search),
		);
}
export function pluginSearch(search: string) {
	return (
		p: Plugin,
		{ fns }: ModelCallbackTools<Contract, "Plugin", "public">,
	) => or(contains(fns, p.name, search), contains(fns, p.description, search));
}

// Boolean fields have no ordering methods. PostgreSQL casts true to 1.
export function flagDescending(key: "official" | "default") {
	return (
		a: Application,
		{ fns }: ModelCallbackTools<Contract, "Application", "public">,
	) => fns.raw`${a[key]}::int`.returns("pg/int4@1").desc();
}
