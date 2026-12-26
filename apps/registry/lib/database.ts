import type { Scalars } from "@prisma/orm-postgres/components/runtime";
import type { SqlMiddleware } from "@prisma/orm-postgres/family-runtime";
import postgres from "@prisma/orm-postgres/runtime";
import { contractFromJson } from "@prisma/orm-postgres/static";
import type { Contract, Models } from "../prisma/contract/contract";
import contractJson from "../prisma/contract/contract.json";
import { logger } from "./logger";
import { createDatabasePool } from "./prisma-connection";

// Pooled connections have no statement_timeout, so this is the only limit on
// how long a transaction can hold its locks there.
const TRANSACTION_TIMEOUT_MS = 5000;

const contract = contractFromJson<Contract>(contractJson);

export type Plugin = Scalars<Models.public_Plugin>;
export type Application = Scalars<Models.public_Application>;
export type Config = Scalars<Models.public_Config>;
export type Stack = Scalars<Models.public_Stack>;
export type RegistryStats = Scalars<Models.public_RegistryStats>;

export function createDatabase(
	connectionString?: string,
	middleware: SqlMiddleware[] = [],
) {
	const pool = createDatabasePool(connectionString);
	pool.on("error", (error) =>
		logger.error("Idle database connection failed", {}, error),
	);
	const client = postgres({
		contract,
		pg: pool,
		middleware,
		transactionOptions: { timeout: TRANSACTION_TIMEOUT_MS },
	});
	let closing: Promise<void> | undefined;
	return {
		client,
		close() {
			// The driver leaves caller-supplied pools open, even after client.close().
			closing ??= client.close().finally(() => pool.end());
			return closing;
		},
	};
}

export type Database = ReturnType<typeof createDatabase>["client"];
export type Transaction = Parameters<Parameters<Database["transaction"]>[0]>[0];

export async function pingDatabase(db: Database) {
	await db.query(
		db.raw.sql`SELECT 1 AS ok`.returnsRow({ ok: "pg/int4@1" }).build(),
	);
}
