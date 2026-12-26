import {
	defineConfig as ormConfig,
	postgres15,
	postgresDriver,
	prisma7Schema,
} from "@prisma/orm-postgres/config";
import { config } from "dotenv";
import { definePrismaConfig } from "prisma/config";
import { isAccelerateUrl } from "./lib/prisma-connection";

config({ quiet: true });

export default definePrismaConfig({
	orm: ormConfig({
		contract: prisma7Schema("prisma/schema.prisma", {
			requiredCapabilities: [...postgres15, ...postgresDriver],
		}),
		output: "prisma/contract",
		migrations: { dir: "prisma/migrations" },
		// Emitting the contract and planning a migration need no database URL.
		// Commands that connect must use the direct connection, never
		// DATABASE_URL_POOLED.
		db: {
			connection:
				process.env.DIRECT_DATABASE_URL ??
				process.env.DATABASE_URL ??
				(isAccelerateUrl(process.env.PRISMA_DATABASE_URL)
					? undefined
					: process.env.PRISMA_DATABASE_URL),
		},
	}),
});
