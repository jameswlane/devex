/* eslint-disable security/detect-non-literal-fs-filename -- for Codacy: the tests open paths they build themselves */
import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { afterEach, beforeEach, it } from "node:test";
import { fileURLToPath } from "node:url";
import { isolatedPath, shell } from "../test-support.mjs";

const script = fileURLToPath(
	new URL("../../apps/cli/test/e2e/docker/zypper-setup.sh", import.meta.url),
);
const repo = "etc/zypp/repos.d/oss.repo";
const index =
	"usr/share/zypp/local/service/openSUSE/repo/opensuse-leap-repoindex.xml";
const refresh = "--non-interactive refresh";
const install = "--non-interactive install --no-recommends curl git";
const tumbleweed = "baseurl=http://download.opensuse.org/tumbleweed/repo/oss/";
const leap = "baseurl=http://cdn.opensuse.org/distribution/leap/16.0/repo/oss/";
const service = '<repoindex disturl="http://cdn.opensuse.org"/>';
const codec = "baseurl=http://codecs.opensuse.org/openh264/";
let root;

function write(file, contents, mode = 0o644) {
	const target = path.join(root, file);
	fs.mkdirSync(path.dirname(target), { recursive: true });
	fs.writeFileSync(target, contents, { mode });
}

function read(file) {
	return fs.readFileSync(path.join(root, file), "utf8");
}

beforeEach(() => {
	root = fs.mkdtempSync(path.join(os.tmpdir(), "zypper-setup-"));
	write(repo, tumbleweed);
	write("etc/zypp/repos.d/openh264.repo", codec);
	write("bin/sleep", '#!/bin/sh\necho "sleep $*" >> calls\n', 0o755);
});

afterEach(() => fs.rmSync(root, { recursive: true, force: true }));

function run(behavior = "exit 0", expectedStatus = 0) {
	write(
		"bin/zypper",
		`#!/bin/sh
echo "$*" >> calls
${behavior}
`,
		0o755,
	);
	const result = spawnSync(shell("sh"), [script, "curl", "git"], {
		cwd: root,
		encoding: "utf8",
		env: { PATH: isolatedPath(path.join(root, "bin")), ZYPPER_ROOT: "." },
	});
	assert.equal(
		result.status,
		expectedStatus,
		result.error?.message ?? result.stderr,
	);
	return read("calls").trim().split("\n");
}

it("keeps the default mirrors and skips sleep on first success", () => {
	write(repo, leap);
	write(index, service);
	assert.deepEqual(run(), [refresh, install]);
	assert.equal(read(repo), leap);
	assert.equal(read(index), service);
});

for (const [distro, url] of [
	["Tumbleweed", tumbleweed],
	["Leap", leap],
]) {
	it(`recovers from a cached mirror redirect on ${distro}`, () => {
		write(repo, url);
		if (distro === "Leap") write(index, service);
		const calls = run(`
if [ "$2" = refresh ]; then
	grep -Fq downloadcontent.opensuse.org ${repo} || exit 1
	if [ -f ${index} ]; then
		grep -Fq downloadcontent.opensuse.org ${index} || exit 1
	fi
fi`);
		assert.deepEqual(calls, [refresh, "sleep 15", refresh, install]);
		assert.equal(read(repo), url.replace(/download|cdn/, "downloadcontent"));
		assert.equal(read("etc/zypp/repos.d/openh264.repo"), codec);
		if (distro === "Leap") {
			assert.equal(read(index), service.replace("cdn", "downloadcontent"));
		}
	});
}

it("refreshes and retries a failed install on the content server", () => {
	const calls = run(`
if [ "$2" = install ]; then
	grep -Fq downloadcontent.opensuse.org ${repo}
fi`);
	assert.deepEqual(calls, [refresh, install, "sleep 15", refresh, install]);
});

it("stops after four failed refreshes", () => {
	assert.deepEqual(run("exit 1", 1), [
		refresh,
		"sleep 15",
		refresh,
		"sleep 30",
		refresh,
		"sleep 45",
		refresh,
	]);
});

it("stops immediately if the repository rewrite fails", () => {
	write("bin/sed", "#!/bin/sh\nexit 2\n", 0o755);
	assert.deepEqual(run("exit 1", 2), [refresh]);
});
