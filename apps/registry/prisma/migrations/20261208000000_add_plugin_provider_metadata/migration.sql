-- Provider metadata from each plugin's metadata.yaml (#865). Additive only:
-- new array columns with empty defaults; existing rows are filled by the
-- next release or sync of each plugin.

-- AlterTable
ALTER TABLE "plugins" ADD COLUMN     "provides" TEXT[] DEFAULT ARRAY[]::TEXT[],
ADD COLUMN     "requires" TEXT[] DEFAULT ARRAY[]::TEXT[],
ADD COLUMN     "roles" TEXT[] DEFAULT ARRAY[]::TEXT[];

-- AlterTable
ALTER TABLE "plugin_versions" ADD COLUMN     "provides" TEXT[] DEFAULT ARRAY[]::TEXT[],
ADD COLUMN     "requires" TEXT[] DEFAULT ARRAY[]::TEXT[],
ADD COLUMN     "roles" TEXT[] DEFAULT ARRAY[]::TEXT[];
