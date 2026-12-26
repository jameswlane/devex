import type { ModelAccessor } from "@prisma/orm-postgres/orm-client";
import type { Contract } from "../prisma/contract/contract";

type Plugin = ModelAccessor<Contract, "Plugin", "public">;

/**
 * Plugin list order shared by every endpoint that lists plugins.
 *
 * A lower priority number means a more preferred plugin (brew 5 before
 * yum 95), so priority sorts ascending, with name as a stable tiebreak.
 */
export const PLUGIN_LIST_ORDER = [
	(p: Plugin) => p.priority.asc(),
	(p: Plugin) => p.name.asc(),
];
