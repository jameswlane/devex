#!/usr/bin/env -S node
import type { Contract as End } from '../../snapshots/bab3c00f6285b7a482657b73564f5b3716eb12dcebd851da273efe49c6df3d1d/contract';
import endContract from '../../snapshots/bab3c00f6285b7a482657b73564f5b3716eb12dcebd851da273efe49c6df3d1d/contract.json' with { type: 'json' };
import {
  Migration,
  MigrationCLI,
  col,
  fn,
  lit,
  primaryKey,
  sql,
} from '@prisma/orm-postgres/migration';

export default class M extends Migration<never, End> {
  override readonly endContractJson = endContract;

  override get operations() {
    return [
      this.createSchema({ schema: 'public' }),
      this.createTable({
        schema: 'public',
        table: 'applications',
        columns: [
          col('author', 'character varying(100)', {
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 100 } },
          }),
          col('binaries', 'jsonb', {
            notNull: true,
            default: lit({}),
            codecRef: { codecId: 'pg/jsonb@1' },
          }),
          col('category', 'character varying(50)', {
            notNull: true,
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 50 } },
          }),
          col('createdAt', 'timestamp(3)', {
            notNull: true,
            default: fn(sql`now()`),
            codecRef: { codecId: 'pg/timestamp-date@1', typeParams: { precision: 3 } },
          }),
          col('default', 'bool', {
            notNull: true,
            default: lit(false),
            codecRef: { codecId: 'pg/bool@1' },
          }),
          col('dependencies', 'text[]', {
            default: lit([]),
            codecRef: { codecId: 'pg/text@1', many: true },
          }),
          col('description', 'text', { notNull: true, codecRef: { codecId: 'pg/text@1' } }),
          col('desktopEnvironments', 'text[]', { codecRef: { codecId: 'pg/text@1', many: true } }),
          col('downloadCount', 'int4', {
            notNull: true,
            default: lit(0),
            codecRef: { codecId: 'pg/int4@1' },
          }),
          col('githubPath', 'character varying(500)', {
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 500 } },
          }),
          col('githubUrl', 'character varying(500)', {
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 500 } },
          }),
          col('homepage', 'character varying(500)', {
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 500 } },
          }),
          col('id', 'text', { notNull: true, codecRef: { codecId: 'pg/text@1' } }),
          col('installMethods', 'jsonb', {
            notNull: true,
            default: lit({}),
            codecRef: { codecId: 'pg/jsonb@1' },
          }),
          col('lastDownload', 'timestamp(3)', {
            codecRef: { codecId: 'pg/timestamp-date@1', typeParams: { precision: 3 } },
          }),
          col('lastSynced', 'timestamp(3)', {
            notNull: true,
            default: fn(sql`now()`),
            codecRef: { codecId: 'pg/timestamp-date@1', typeParams: { precision: 3 } },
          }),
          col('latestVersion', 'character varying(50)', {
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 50 } },
          }),
          col('license', 'character varying(50)', {
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 50 } },
          }),
          col('name', 'character varying(100)', {
            notNull: true,
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 100 } },
          }),
          col('official', 'bool', {
            notNull: true,
            default: lit(false),
            codecRef: { codecId: 'pg/bool@1' },
          }),
          col('platforms', 'jsonb', {
            notNull: true,
            default: lit({}),
            codecRef: { codecId: 'pg/jsonb@1' },
          }),
          col('repository', 'character varying(500)', {
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 500 } },
          }),
          col('supportsLinux', 'bool', {
            notNull: true,
            default: lit(false),
            codecRef: { codecId: 'pg/bool@1' },
          }),
          col('supportsMacOS', 'bool', {
            notNull: true,
            default: lit(false),
            codecRef: { codecId: 'pg/bool@1' },
          }),
          col('supportsWindows', 'bool', {
            notNull: true,
            default: lit(false),
            codecRef: { codecId: 'pg/bool@1' },
          }),
          col('tags', 'text[]', { codecRef: { codecId: 'pg/text@1', many: true } }),
          col('updatedAt', 'timestamp(3)', {
            notNull: true,
            codecRef: { codecId: 'pg/timestamp-date@1', typeParams: { precision: 3 } },
          }),
          col('version', 'character varying(50)', {
            notNull: true,
            default: lit('latest'),
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 50 } },
          }),
        ],
        constraints: [primaryKey(['id'])],
      }),
      this.createTable({
        schema: 'public',
        table: 'configs',
        columns: [
          col('author', 'character varying(100)', {
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 100 } },
          }),
          col('binaries', 'jsonb', {
            notNull: true,
            default: lit({}),
            codecRef: { codecId: 'pg/jsonb@1' },
          }),
          col('category', 'character varying(50)', {
            notNull: true,
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 50 } },
          }),
          col('conflicts', 'text[]', {
            default: lit([]),
            codecRef: { codecId: 'pg/text@1', many: true },
          }),
          col('content', 'jsonb', { notNull: true, codecRef: { codecId: 'pg/jsonb@1' } }),
          col('createdAt', 'timestamp(3)', {
            notNull: true,
            default: fn(sql`now()`),
            codecRef: { codecId: 'pg/timestamp-date@1', typeParams: { precision: 3 } },
          }),
          col('dependencies', 'text[]', {
            default: lit([]),
            codecRef: { codecId: 'pg/text@1', many: true },
          }),
          col('description', 'text', { notNull: true, codecRef: { codecId: 'pg/text@1' } }),
          col('downloadCount', 'int4', {
            notNull: true,
            default: lit(0),
            codecRef: { codecId: 'pg/int4@1' },
          }),
          col('githubPath', 'character varying(500)', {
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 500 } },
          }),
          col('githubUrl', 'character varying(500)', {
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 500 } },
          }),
          col('homepage', 'character varying(500)', {
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 500 } },
          }),
          col('id', 'text', { notNull: true, codecRef: { codecId: 'pg/text@1' } }),
          col('lastDownload', 'timestamp(3)', {
            codecRef: { codecId: 'pg/timestamp-date@1', typeParams: { precision: 3 } },
          }),
          col('lastSynced', 'timestamp(3)', {
            notNull: true,
            default: fn(sql`now()`),
            codecRef: { codecId: 'pg/timestamp-date@1', typeParams: { precision: 3 } },
          }),
          col('latestVersion', 'character varying(50)', {
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 50 } },
          }),
          col('license', 'character varying(50)', {
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 50 } },
          }),
          col('name', 'character varying(100)', {
            notNull: true,
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 100 } },
          }),
          col('platforms', 'text[]', { codecRef: { codecId: 'pg/text@1', many: true } }),
          col('repository', 'character varying(500)', {
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 500 } },
          }),
          col('schema', 'jsonb', { codecRef: { codecId: 'pg/jsonb@1' } }),
          col('type', 'character varying(20)', {
            notNull: true,
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 20 } },
          }),
          col('updatedAt', 'timestamp(3)', {
            notNull: true,
            codecRef: { codecId: 'pg/timestamp-date@1', typeParams: { precision: 3 } },
          }),
          col('variables', 'jsonb', {
            notNull: true,
            default: lit({}),
            codecRef: { codecId: 'pg/jsonb@1' },
          }),
          col('version', 'character varying(50)', {
            notNull: true,
            default: lit('latest'),
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 50 } },
          }),
        ],
        constraints: [primaryKey(['id'])],
      }),
      this.createTable({
        schema: 'public',
        table: 'plugin_versions',
        columns: [
          col('apiVersion', 'character varying(50)', {
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 50 } },
          }),
          col('binaries', 'jsonb', {
            notNull: true,
            default: lit({}),
            codecRef: { codecId: 'pg/jsonb@1' },
          }),
          col('checksumsUrl', 'character varying(500)', {
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 500 } },
          }),
          col('commitSha', 'character varying(64)', {
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 64 } },
          }),
          col('createdAt', 'timestamp(3)', {
            notNull: true,
            default: fn(sql`now()`),
            codecRef: { codecId: 'pg/timestamp-date@1', typeParams: { precision: 3 } },
          }),
          col('id', 'text', { notNull: true, codecRef: { codecId: 'pg/text@1' } }),
          col('pluginId', 'text', { notNull: true, codecRef: { codecId: 'pg/text@1' } }),
          col('prerelease', 'bool', {
            notNull: true,
            default: lit(false),
            codecRef: { codecId: 'pg/bool@1' },
          }),
          col('provides', 'text[]', {
            default: lit([]),
            codecRef: { codecId: 'pg/text@1', many: true },
          }),
          col('publishedAt', 'timestamp(3)', {
            notNull: true,
            default: fn(sql`now()`),
            codecRef: { codecId: 'pg/timestamp-date@1', typeParams: { precision: 3 } },
          }),
          col('releaseUrl', 'character varying(500)', {
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 500 } },
          }),
          col('requires', 'text[]', {
            default: lit([]),
            codecRef: { codecId: 'pg/text@1', many: true },
          }),
          col('roles', 'text[]', {
            default: lit([]),
            codecRef: { codecId: 'pg/text@1', many: true },
          }),
          col('sdkVersion', 'character varying(50)', {
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 50 } },
          }),
          col('source', 'character varying(20)', {
            notNull: true,
            default: lit('webhook'),
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 20 } },
          }),
          col('tag', 'character varying(200)', {
            notNull: true,
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 200 } },
          }),
          col('updatedAt', 'timestamp(3)', {
            notNull: true,
            codecRef: { codecId: 'pg/timestamp-date@1', typeParams: { precision: 3 } },
          }),
          col('version', 'character varying(50)', {
            notNull: true,
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 50 } },
          }),
        ],
        constraints: [primaryKey(['id'])],
      }),
      this.createTable({
        schema: 'public',
        table: 'plugins',
        columns: [
          col('apiVersion', 'character varying(50)', {
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 50 } },
          }),
          col('author', 'character varying(100)', {
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 100 } },
          }),
          col('binaries', 'jsonb', {
            notNull: true,
            default: lit({}),
            codecRef: { codecId: 'pg/jsonb@1' },
          }),
          col('conflicts', 'text[]', {
            default: lit([]),
            codecRef: { codecId: 'pg/text@1', many: true },
          }),
          col('createdAt', 'timestamp(3)', {
            notNull: true,
            default: fn(sql`now()`),
            codecRef: { codecId: 'pg/timestamp-date@1', typeParams: { precision: 3 } },
          }),
          col('dependencies', 'text[]', {
            default: lit([]),
            codecRef: { codecId: 'pg/text@1', many: true },
          }),
          col('description', 'text', { notNull: true, codecRef: { codecId: 'pg/text@1' } }),
          col('downloadCount', 'int4', {
            notNull: true,
            default: lit(0),
            codecRef: { codecId: 'pg/int4@1' },
          }),
          col('githubPath', 'character varying(500)', {
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 500 } },
          }),
          col('githubUrl', 'character varying(500)', {
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 500 } },
          }),
          col('homepage', 'character varying(500)', {
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 500 } },
          }),
          col('id', 'text', { notNull: true, codecRef: { codecId: 'pg/text@1' } }),
          col('lastDownload', 'timestamp(3)', {
            codecRef: { codecId: 'pg/timestamp-date@1', typeParams: { precision: 3 } },
          }),
          col('lastSynced', 'timestamp(3)', {
            notNull: true,
            default: fn(sql`now()`),
            codecRef: { codecId: 'pg/timestamp-date@1', typeParams: { precision: 3 } },
          }),
          col('latestVersion', 'character varying(50)', {
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 50 } },
          }),
          col('license', 'character varying(50)', {
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 50 } },
          }),
          col('name', 'character varying(100)', {
            notNull: true,
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 100 } },
          }),
          col('platforms', 'text[]', {
            default: lit(['linux', 'macos', 'windows']),
            codecRef: { codecId: 'pg/text@1', many: true },
          }),
          col('priority', 'int4', {
            notNull: true,
            default: lit(50),
            codecRef: { codecId: 'pg/int4@1' },
          }),
          col('provides', 'text[]', {
            default: lit([]),
            codecRef: { codecId: 'pg/text@1', many: true },
          }),
          col('repository', 'character varying(500)', {
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 500 } },
          }),
          col('requires', 'text[]', {
            default: lit([]),
            codecRef: { codecId: 'pg/text@1', many: true },
          }),
          col('roles', 'text[]', {
            default: lit([]),
            codecRef: { codecId: 'pg/text@1', many: true },
          }),
          col('sdkVersion', 'character varying(50)', {
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 50 } },
          }),
          col('shortName', 'character varying(50)', {
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 50 } },
          }),
          col('status', 'character varying(20)', {
            notNull: true,
            default: lit('active'),
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 20 } },
          }),
          col('supports', 'jsonb', {
            notNull: true,
            default: lit({}),
            codecRef: { codecId: 'pg/jsonb@1' },
          }),
          col('type', 'character varying(50)', {
            notNull: true,
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 50 } },
          }),
          col('updatedAt', 'timestamp(3)', {
            notNull: true,
            codecRef: { codecId: 'pg/timestamp-date@1', typeParams: { precision: 3 } },
          }),
          col('version', 'character varying(50)', {
            notNull: true,
            default: lit('latest'),
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 50 } },
          }),
        ],
        constraints: [primaryKey(['id'])],
      }),
      this.createTable({
        schema: 'public',
        table: 'registry_stats',
        columns: [
          col('dailyDownloads', 'int4', {
            notNull: true,
            default: lit(0),
            codecRef: { codecId: 'pg/int4@1' },
          }),
          col('date', 'timestamp(3)', {
            notNull: true,
            default: fn(sql`now()`),
            codecRef: { codecId: 'pg/timestamp-date@1', typeParams: { precision: 3 } },
          }),
          col('id', 'text', { notNull: true, codecRef: { codecId: 'pg/text@1' } }),
          col('linuxSupported', 'int4', {
            notNull: true,
            default: lit(0),
            codecRef: { codecId: 'pg/int4@1' },
          }),
          col('macosSupported', 'int4', {
            notNull: true,
            default: lit(0),
            codecRef: { codecId: 'pg/int4@1' },
          }),
          col('totalApplications', 'int4', {
            notNull: true,
            default: lit(0),
            codecRef: { codecId: 'pg/int4@1' },
          }),
          col('totalConfigs', 'int4', {
            notNull: true,
            default: lit(0),
            codecRef: { codecId: 'pg/int4@1' },
          }),
          col('totalDownloads', 'int4', {
            notNull: true,
            default: lit(0),
            codecRef: { codecId: 'pg/int4@1' },
          }),
          col('totalPlugins', 'int4', {
            notNull: true,
            default: lit(0),
            codecRef: { codecId: 'pg/int4@1' },
          }),
          col('totalStacks', 'int4', {
            notNull: true,
            default: lit(0),
            codecRef: { codecId: 'pg/int4@1' },
          }),
          col('windowsSupported', 'int4', {
            notNull: true,
            default: lit(0),
            codecRef: { codecId: 'pg/int4@1' },
          }),
        ],
        constraints: [primaryKey(['id'])],
      }),
      this.createTable({
        schema: 'public',
        table: 'stacks',
        columns: [
          col('applications', 'text[]', { codecRef: { codecId: 'pg/text@1', many: true } }),
          col('author', 'character varying(100)', {
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 100 } },
          }),
          col('binaries', 'jsonb', {
            notNull: true,
            default: lit({}),
            codecRef: { codecId: 'pg/jsonb@1' },
          }),
          col('category', 'character varying(50)', {
            notNull: true,
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 50 } },
          }),
          col('configs', 'text[]', { codecRef: { codecId: 'pg/text@1', many: true } }),
          col('conflicts', 'text[]', {
            default: lit([]),
            codecRef: { codecId: 'pg/text@1', many: true },
          }),
          col('createdAt', 'timestamp(3)', {
            notNull: true,
            default: fn(sql`now()`),
            codecRef: { codecId: 'pg/timestamp-date@1', typeParams: { precision: 3 } },
          }),
          col('dependencies', 'text[]', {
            default: lit([]),
            codecRef: { codecId: 'pg/text@1', many: true },
          }),
          col('description', 'text', { notNull: true, codecRef: { codecId: 'pg/text@1' } }),
          col('desktopEnvironments', 'text[]', { codecRef: { codecId: 'pg/text@1', many: true } }),
          col('downloadCount', 'int4', {
            notNull: true,
            default: lit(0),
            codecRef: { codecId: 'pg/int4@1' },
          }),
          col('githubPath', 'character varying(500)', {
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 500 } },
          }),
          col('githubUrl', 'character varying(500)', {
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 500 } },
          }),
          col('homepage', 'character varying(500)', {
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 500 } },
          }),
          col('id', 'text', { notNull: true, codecRef: { codecId: 'pg/text@1' } }),
          col('lastDownload', 'timestamp(3)', {
            codecRef: { codecId: 'pg/timestamp-date@1', typeParams: { precision: 3 } },
          }),
          col('lastSynced', 'timestamp(3)', {
            notNull: true,
            default: fn(sql`now()`),
            codecRef: { codecId: 'pg/timestamp-date@1', typeParams: { precision: 3 } },
          }),
          col('latestVersion', 'character varying(50)', {
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 50 } },
          }),
          col('license', 'character varying(50)', {
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 50 } },
          }),
          col('name', 'character varying(100)', {
            notNull: true,
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 100 } },
          }),
          col('platforms', 'text[]', { codecRef: { codecId: 'pg/text@1', many: true } }),
          col('plugins', 'text[]', { codecRef: { codecId: 'pg/text@1', many: true } }),
          col('prerequisites', 'jsonb', {
            notNull: true,
            default: lit([]),
            codecRef: { codecId: 'pg/jsonb@1' },
          }),
          col('repository', 'character varying(500)', {
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 500 } },
          }),
          col('updatedAt', 'timestamp(3)', {
            notNull: true,
            codecRef: { codecId: 'pg/timestamp-date@1', typeParams: { precision: 3 } },
          }),
          col('variables', 'jsonb', {
            notNull: true,
            default: lit({}),
            codecRef: { codecId: 'pg/jsonb@1' },
          }),
          col('version', 'character varying(50)', {
            notNull: true,
            default: lit('latest'),
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 50 } },
          }),
        ],
        constraints: [primaryKey(['id'])],
      }),
      this.createTable({
        schema: 'public',
        table: 'sync_logs',
        columns: [
          col('action', 'character varying(20)', {
            notNull: true,
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 20 } },
          }),
          col('changes', 'jsonb', { codecRef: { codecId: 'pg/jsonb@1' } }),
          col('createdAt', 'timestamp(3)', {
            notNull: true,
            default: fn(sql`now()`),
            codecRef: { codecId: 'pg/timestamp-date@1', typeParams: { precision: 3 } },
          }),
          col('error', 'text', { codecRef: { codecId: 'pg/text@1' } }),
          col('githubUrl', 'character varying(500)', {
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 500 } },
          }),
          col('id', 'text', { notNull: true, codecRef: { codecId: 'pg/text@1' } }),
          col('name', 'character varying(100)', {
            notNull: true,
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 100 } },
          }),
          col('success', 'bool', { notNull: true, codecRef: { codecId: 'pg/bool@1' } }),
          col('type', 'character varying(20)', {
            notNull: true,
            codecRef: { codecId: 'sql/varchar@1', typeParams: { length: 20 } },
          }),
        ],
        constraints: [primaryKey(['id'])],
      }),
      this.createIndex({
        schema: 'public',
        table: 'applications',
        index: 'applications_category_idx',
        columns: ['category'],
      }),
      this.createIndex({
        schema: 'public',
        table: 'applications',
        index: 'applications_default_idx',
        columns: ['default'],
      }),
      this.createIndex({
        schema: 'public',
        table: 'applications',
        index: 'applications_name_idx',
        columns: ['name'],
      }),
      this.createIndex({
        schema: 'public',
        table: 'applications',
        index: 'applications_name_key',
        columns: ['name'],
        extras: { unique: true },
      }),
      this.createIndex({
        schema: 'public',
        table: 'applications',
        index: 'applications_official_idx',
        columns: ['official'],
      }),
      this.createIndex({
        schema: 'public',
        table: 'applications',
        index: 'applications_platforms_idx',
        columns: ['platforms'],
        extras: { type: 'gin' },
      }),
      this.createIndex({
        schema: 'public',
        table: 'applications',
        index: 'applications_supportsLinux_idx',
        columns: ['supportsLinux'],
      }),
      this.createIndex({
        schema: 'public',
        table: 'applications',
        index: 'applications_supportsMacOS_idx',
        columns: ['supportsMacOS'],
      }),
      this.createIndex({
        schema: 'public',
        table: 'applications',
        index: 'applications_supportsWindows_idx',
        columns: ['supportsWindows'],
      }),
      this.createIndex({
        schema: 'public',
        table: 'applications',
        index: 'idx_applications_category_linux',
        columns: ['category', 'supportsLinux'],
      }),
      this.createIndex({
        schema: 'public',
        table: 'applications',
        index: 'idx_applications_category_macos',
        columns: ['category', 'supportsMacOS'],
      }),
      this.createIndex({
        schema: 'public',
        table: 'applications',
        index: 'idx_applications_category_official',
        columns: ['category', { name: 'official', direction: 'desc' }],
      }),
      this.createIndex({
        schema: 'public',
        table: 'applications',
        index: 'idx_applications_category_windows',
        columns: ['category', 'supportsWindows'],
      }),
      this.createIndex({
        schema: 'public',
        table: 'applications',
        index: 'idx_applications_official_default_name',
        columns: [
          { name: 'official', direction: 'desc' },
          { name: 'default', direction: 'desc' },
          { name: 'name', direction: 'asc' },
        ],
      }),
      this.createIndex({
        schema: 'public',
        table: 'configs',
        index: 'configs_category_idx',
        columns: ['category'],
      }),
      this.createIndex({
        schema: 'public',
        table: 'configs',
        index: 'configs_name_idx',
        columns: ['name'],
      }),
      this.createIndex({
        schema: 'public',
        table: 'configs',
        index: 'configs_name_key',
        columns: ['name'],
        extras: { unique: true },
      }),
      this.createIndex({
        schema: 'public',
        table: 'configs',
        index: 'configs_type_idx',
        columns: ['type'],
      }),
      this.createIndex({
        schema: 'public',
        table: 'configs',
        index: 'idx_configs_category_downloads',
        columns: ['category', { name: 'downloadCount', direction: 'desc' }],
      }),
      this.createIndex({
        schema: 'public',
        table: 'configs',
        index: 'idx_configs_category_type',
        columns: ['category', 'type'],
      }),
      this.createIndex({
        schema: 'public',
        table: 'configs',
        index: 'idx_configs_downloads_recent',
        columns: [
          { name: 'downloadCount', direction: 'desc' },
          { name: 'lastDownload', direction: 'desc' },
        ],
      }),
      this.createIndex({
        schema: 'public',
        table: 'plugin_versions',
        index: 'plugin_versions_pluginId_publishedAt_idx',
        columns: ['pluginId', { name: 'publishedAt', direction: 'desc' }],
      }),
      this.createIndex({
        schema: 'public',
        table: 'plugin_versions',
        index: 'plugin_versions_pluginId_version_key',
        columns: ['pluginId', 'version'],
        extras: { unique: true },
      }),
      this.createIndex({
        schema: 'public',
        table: 'plugins',
        index: 'idx_plugins_downloads_recent',
        columns: [
          { name: 'downloadCount', direction: 'desc' },
          { name: 'lastDownload', direction: 'desc' },
        ],
      }),
      this.createIndex({
        schema: 'public',
        table: 'plugins',
        index: 'idx_plugins_status_priority_name',
        columns: [
          'status',
          { name: 'priority', direction: 'desc' },
          { name: 'name', direction: 'asc' },
        ],
      }),
      this.createIndex({
        schema: 'public',
        table: 'plugins',
        index: 'idx_plugins_type_priority',
        columns: ['type', { name: 'priority', direction: 'desc' }],
      }),
      this.createIndex({
        schema: 'public',
        table: 'plugins',
        index: 'idx_plugins_type_status',
        columns: ['type', 'status'],
      }),
      this.createIndex({
        schema: 'public',
        table: 'plugins',
        index: 'plugins_name_idx',
        columns: ['name'],
      }),
      this.createIndex({
        schema: 'public',
        table: 'plugins',
        index: 'plugins_name_key',
        columns: ['name'],
        extras: { unique: true },
      }),
      this.createIndex({
        schema: 'public',
        table: 'plugins',
        index: 'plugins_priority_idx',
        columns: ['priority'],
      }),
      this.createIndex({
        schema: 'public',
        table: 'plugins',
        index: 'plugins_shortName_idx',
        columns: ['shortName'],
      }),
      this.createIndex({
        schema: 'public',
        table: 'plugins',
        index: 'plugins_status_idx',
        columns: ['status'],
      }),
      this.createIndex({
        schema: 'public',
        table: 'plugins',
        index: 'plugins_type_idx',
        columns: ['type'],
      }),
      this.createIndex({
        schema: 'public',
        table: 'registry_stats',
        index: 'registry_stats_date_key',
        columns: ['date'],
        extras: { unique: true },
      }),
      this.createIndex({
        schema: 'public',
        table: 'stacks',
        index: 'idx_stacks_category_downloads',
        columns: ['category', { name: 'downloadCount', direction: 'desc' }],
      }),
      this.createIndex({
        schema: 'public',
        table: 'stacks',
        index: 'idx_stacks_downloads_recent',
        columns: [
          { name: 'downloadCount', direction: 'desc' },
          { name: 'lastDownload', direction: 'desc' },
        ],
      }),
      this.createIndex({
        schema: 'public',
        table: 'stacks',
        index: 'stacks_category_idx',
        columns: ['category'],
      }),
      this.createIndex({
        schema: 'public',
        table: 'stacks',
        index: 'stacks_name_idx',
        columns: ['name'],
      }),
      this.createIndex({
        schema: 'public',
        table: 'stacks',
        index: 'stacks_name_key',
        columns: ['name'],
        extras: { unique: true },
      }),
      this.createIndex({
        schema: 'public',
        table: 'sync_logs',
        index: 'idx_sync_logs_success_created',
        columns: ['success', { name: 'createdAt', direction: 'desc' }],
      }),
      this.createIndex({
        schema: 'public',
        table: 'sync_logs',
        index: 'idx_sync_logs_type_created',
        columns: ['type', { name: 'createdAt', direction: 'desc' }],
      }),
      this.createIndex({
        schema: 'public',
        table: 'sync_logs',
        index: 'sync_logs_createdAt_idx',
        columns: ['createdAt'],
      }),
      this.createIndex({
        schema: 'public',
        table: 'sync_logs',
        index: 'sync_logs_success_idx',
        columns: ['success'],
      }),
      this.createIndex({
        schema: 'public',
        table: 'sync_logs',
        index: 'sync_logs_type_idx',
        columns: ['type'],
      }),
      this.addForeignKey({
        schema: 'public',
        table: 'plugin_versions',
        foreignKey: {
          name: 'plugin_versions_pluginId_fkey',
          columns: ['pluginId'],
          references: { schema: 'public', table: 'plugins', columns: ['id'] },
          onDelete: 'cascade',
          onUpdate: 'cascade',
        },
      }),
    ];
  }
}

MigrationCLI.run(import.meta.url, M);
