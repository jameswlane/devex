import { existsSync, readdirSync, readFileSync } from "node:fs";
import { join, resolve } from "node:path";
import {
	act,
	cleanup,
	fireEvent,
	render,
	screen,
	within,
} from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { load } from "js-yaml";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { GET } from "./api/health/route";
import Page from "./page";
import {
	catalog,
	examples,
	restore,
	snapshot,
	storageKey,
	toYaml,
} from "./setups";

// jsdom does not implement native dialog methods.
HTMLDialogElement.prototype.showModal = function () {
	this.open = true;
};
HTMLDialogElement.prototype.close = function () {
	this.open = false;
};

// jsdom does not implement Web Locks. Run each callback in request order.
const locks = {
	request: vi.fn((_key: string, work: () => void) =>
		Promise.resolve().then(work),
	),
};
beforeEach(() => {
	Object.defineProperty(navigator, "locks", {
		configurable: true,
		value: locks,
	});
	locks.request.mockClear();
});
afterEach(() => {
	cleanup();
	vi.restoreAllMocks();
	localStorage.clear();
	delete document.documentElement.dataset.theme;
});

const button = (name: string) => screen.getByRole("button", { name });

it("reports local storage without an account or external service", async () => {
	expect(await GET().json()).toEqual({ status: "ok", storage: "browser" });
});
it("exports catalog application names for config.yaml without redefining entries", () => {
	const setup = {
		...examples[0],
		name: "Private name",
		tags: ["private"],
		apps: ["Go", "git", "ripgrep"] as const,
	};
	const yaml = toYaml({ ...setup, apps: [...setup.apps], platform: "debian" });
	expect(yaml).toBe("applications:\n  - Go\n  - git\n  - ripgrep\n");
	expect(load(yaml)).toEqual({
		applications: ["Go", "git", "ripgrep"],
	});
	expect(toYaml({ ...setup, apps: [] })).toBe("applications: []\n");
});

it("keeps every editor app name and provider in step with the CLI catalog", () => {
	const configRoot = resolve(__dirname, "../../cli/config");
	const appDirs = [
		join(configRoot, "applications"),
		join(configRoot, "environments", "programming-languages"),
		join(configRoot, "environments", "shell"),
	];
	type CatalogInstall = { provider?: string; platforms?: string[] };
	type CatalogEntry = { name?: string; install?: CatalogInstall[] };
	const cliApps = new Map<string, CatalogEntry>();
	function collect(dir: string) {
		for (const item of readdirSync(dir, { withFileTypes: true })) {
			const fullPath = join(dir, item.name);
			if (item.isDirectory()) {
				collect(fullPath);
				continue;
			}
			if (!item.name.endsWith(".yaml") && !item.name.endsWith(".yml")) continue;
			const parsed = load(readFileSync(fullPath, "utf8")) as CatalogEntry;
			if (parsed?.name) cliApps.set(parsed.name, parsed);
		}
	}
	for (const dir of appDirs) {
		if (existsSync(dir)) collect(dir);
	}

	const matchesPlatform = (
		platforms: string[] | undefined,
		target: "ubuntu" | "debian",
	) =>
		!platforms?.length ||
		platforms.includes(target) ||
		platforms.includes("linux");

	for (const app of catalog) {
		const cliEntry = cliApps.get(app.name);
		expect(
			cliEntry,
			`CLI catalog entry missing for exact name "${app.name}"`,
		).toBeDefined();
		const installs = cliEntry?.install ?? [];
		const ubuntuOption = installs.find((opt) =>
			matchesPlatform(opt.platforms, "ubuntu"),
		);
		const debianOption = installs.find((opt) =>
			matchesPlatform(opt.platforms, "debian"),
		);
		expect(ubuntuOption?.provider, `${app.name} on ubuntu`).toBe(app.provider);
		expect(debianOption?.provider, `${app.name} on debian`).toBe(app.provider);
	}
});
it.each([
	"{",
	snapshot([]),
	snapshot([{ ...examples[0], name: " Laptop " }]),
	snapshot([{ ...examples[0], tags: ["work", "work"] }]),
	snapshot([examples[0], examples[0]]),
	JSON.stringify({ version: 2, setups: examples }),
	JSON.stringify({
		version: 1,
		setups: [{ ...examples[0], apps: ["unrecognized"] }],
	}),
	JSON.stringify({
		version: 1,
		setups: [{ ...examples[0], platform: "ubuntu\nhook: bad" }],
	}),
])("rejects malformed, unsupported or ambiguous backups %#", (raw) => {
	expect(() => restore(raw)).toThrow();
});

it("saves edits, reloads the browser and copies the selected YAML", async () => {
	const user = userEvent.setup();
	const { unmount } = render(<Page />);
	await user.click(button("Remove git"));
	await user.selectOptions(screen.getByLabelText("Target platform"), "debian");
	unmount();
	render(<Page />);
	expect(screen.queryByRole("button", { name: "Remove git" })).toBeNull();
	expect(
		(screen.getByLabelText("Target platform") as HTMLSelectElement).value,
	).toBe("debian");
	await user.click(button("Copy YAML"));
	const text = await navigator.clipboard.readText();
	expect(text).toContain("  - Go");
	expect(text).not.toContain("  - git");
	expect(text).toBe(toYaml(restore(localStorage.getItem(storageKey) ?? "")[0]));
});

it("downloads config.yaml and explains how to install it without changing the default install", async () => {
	const user = userEvent.setup();
	const createObjectURL = vi
		.spyOn(URL, "createObjectURL")
		.mockReturnValue("blob:config");
	vi.spyOn(URL, "revokeObjectURL").mockImplementation(() => undefined);
	const clicks: string[] = [];
	vi.spyOn(HTMLAnchorElement.prototype, "click").mockImplementation(function (
		this: HTMLAnchorElement,
	) {
		clicks.push(this.download);
	});
	render(<Page />);
	expect(screen.getByRole("heading", { name: "config.yaml" })).toBeTruthy();
	const steps = screen.getAllByRole("listitem").map((item) => item.textContent);
	expect(steps).toContain(
		"Preview with devex install --config ./config.yaml --dry-run.",
	);
	expect(steps).toContain("Install with devex install --config ./config.yaml.");
	expect(steps.join()).not.toContain("~/.config/devex/config.yaml");
	expect(screen.getByText(/the default install stay as they are/)).toBeTruthy();
	expect(screen.getByText("~/.config/devex/config.yaml")).toBeTruthy();
	await user.click(button("Download config.yaml"));
	expect(createObjectURL).toHaveBeenCalledTimes(1);
	expect(clicks).toEqual(["config.yaml"]);
});

it("creates a tagged setup, selects apps, finds it and deletes it with confirmation", async () => {
	const user = userEvent.setup();
	render(<Page />);
	await user.click(button("New setup"));
	const name = screen.getByLabelText("Setup name");
	await user.type(name, examples[0].name);
	await user.click(button("Create setup"));
	expect(screen.getByRole("alert").textContent).toMatch(/unique/);
	await user.clear(name);
	await user.type(name, "Laptop");
	await user.type(screen.getByLabelText(/Tags,/), "travel, ops");
	await user.click(button("Create setup"));
	expect(button("Download config.yaml").hasAttribute("disabled")).toBe(true);
	await user.click(button("Add app"));
	await user.click(
		within(screen.getByRole("dialog")).getByRole("button", { name: /Rust/ }),
	);
	await user.click(button("Done"));
	expect(button("Download config.yaml").hasAttribute("disabled")).toBe(false);
	await user.type(screen.getByRole("searchbox"), "travel");
	expect(screen.getByRole("button", { name: /Laptop/ })).toBeTruthy();
	expect(screen.queryByRole("button", { name: /Go workstation/ })).toBeNull();
	await user.click(button("Delete setup"));
	await user.click(button("Confirm deletion"));
	expect(restore(localStorage.getItem(storageKey) ?? "")).toEqual(examples);
});

it("restores only after confirmation and keeps the original workspace on invalid import", async () => {
	const user = userEvent.setup();
	localStorage.setItem(storageKey, snapshot(examples));
	render(<Page />);
	const file = screen.getByLabelText("Backup file");
	fireEvent.change(file, {
		target: { files: [{ text: () => Promise.resolve("not json") }] },
	});
	const storage = within(screen.getByRole("complementary"));
	expect((await storage.findByRole("alert")).textContent).toMatch(
		/Cannot restore/,
	);
	const backup = snapshot([examples[2]]);
	fireEvent.change(file, {
		target: { files: [{ text: () => Promise.resolve(backup) }] },
	});
	const confirm = within(await screen.findByRole("dialog"));
	expect(storage.queryByRole("alert")).toBeNull();
	expect(
		confirm.getByRole("button", { name: "Back up current setups" }),
	).toBeTruthy();
	await user.click(confirm.getByRole("button", { name: "Cancel" }));
	expect(screen.queryByRole("dialog")).toBeNull();
	fireEvent.change(file, {
		target: { files: [{ text: () => Promise.resolve(backup) }] },
	});
	await screen.findByRole("dialog");
	expect(localStorage.getItem(storageKey)).toBe(snapshot(examples));
	await user.click(button("Replace all setups"));
	expect(localStorage.getItem(storageKey)).toBe(backup);
	expect(screen.getByRole("heading", { level: 1 }).textContent).toBe(
		examples[2].name,
	);
});

it("preserves a newer snapshot from another tab and keeps local edits available", async () => {
	const user = userEvent.setup();
	render(<Page />);
	const newer = snapshot([examples[1]]);
	localStorage.setItem(storageKey, newer);
	await user.click(button("Remove tmux"));
	expect(screen.getByRole("alert").textContent).toMatch(/Another tab/);
	expect(screen.queryByText("This browser only")).toBeNull();
	expect(screen.getByRole("heading", { name: "Not saved" })).toBeTruthy();
	expect(
		within(screen.getByRole("alert")).getByRole("button", {
			name: "Back up all",
		}),
	).toBeTruthy();
	expect(localStorage.getItem(storageKey)).toBe(newer);
	expect(screen.queryByRole("button", { name: "Remove tmux" })).toBeNull();
});
it("only replaces unreadable local data on a confirmed restore", async () => {
	const user = userEvent.setup();
	localStorage.setItem(storageKey, "invalid");
	render(<Page />);
	await user.click(button("Remove git"));
	expect(screen.getByRole("alert").textContent).toMatch(/unavailable/);
	expect(localStorage.getItem(storageKey)).toBe("invalid");
	const backup = snapshot([examples[2]]);
	fireEvent.change(screen.getByLabelText("Backup file"), {
		target: { files: [{ text: () => Promise.resolve(backup) }] },
	});
	await user.click(
		await screen.findByRole("button", { name: "Replace all setups" }),
	);
	expect(localStorage.getItem(storageKey)).toBe(backup);
	expect(screen.queryByRole("alert")).toBeNull();
});
it("keeps the editor and theme switcher usable when storage is blocked", async () => {
	const user = userEvent.setup();
	render(<Page />);
	vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
		throw new Error("blocked");
	});
	await user.selectOptions(screen.getByLabelText("Theme"), "dark");
	expect(document.documentElement.dataset.theme).toBe("dark");
	await user.click(button("Remove git"));
	expect(screen.getByRole("alert").textContent).toMatch(/Could not save/);
	expect(localStorage.getItem(storageKey)).toBeNull();
	const backup = snapshot([examples[2]]);
	fireEvent.change(screen.getByLabelText("Backup file"), {
		target: { files: [{ text: () => Promise.resolve(backup) }] },
	});
	await user.click(
		await screen.findByRole("button", { name: "Replace all setups" }),
	);
	expect(screen.getByText("Backup loaded in memory only.")).toBeTruthy();
	expect(localStorage.getItem(storageKey)).toBeNull();
});

it("keeps free-form workspace metadata out of YAML", () => {
	const setup = examples[0];
	expect(
		toYaml({ ...setup, name: "Work: #1\nother: value", tags: ["example"] }),
	).toBe(toYaml(setup));
});

it("checks for changes under the workspace lock before either tab writes", () => {
	const first = render(<Page />);
	const second = render(<Page />);
	const pending: Array<() => void> = [];
	const queue = (_key: string, work: () => void) =>
		new Promise<void>((resolve) => {
			pending.push(() => {
				work();
				resolve();
			});
		});
	locks.request.mockImplementationOnce(queue).mockImplementationOnce(queue);
	fireEvent.click(
		within(first.container).getByRole("button", { name: "Remove git" }),
	);
	fireEvent.click(
		within(second.container).getByRole("button", { name: "Remove curl" }),
	);
	expect(locks.request.mock.calls.map(([key]) => key)).toEqual([
		storageKey,
		storageKey,
	]);
	expect(localStorage.getItem(storageKey)).toBeNull();
	act(() => {
		for (const save of pending) save();
	});
	const saved = restore(localStorage.getItem(storageKey) ?? "")[0];
	expect(saved.apps).not.toContain("git");
	expect(saved.apps).toContain("curl");
	expect(within(second.container).getByRole("alert").textContent).toMatch(
		/Another tab/,
	);
});

it("reports a manual fallback when clipboard access is denied", async () => {
	const user = userEvent.setup();
	vi.spyOn(navigator.clipboard, "writeText").mockRejectedValue(
		new Error("denied"),
	);
	render(<Page />);
	await user.click(button("Copy YAML"));
	expect(await screen.findByText(/copy the text manually/)).toBeTruthy();
});
it("applies and stores light, dark and system preferences", async () => {
	const user = userEvent.setup();
	render(<Page />);
	for (const theme of ["dark", "light", "system"]) {
		await user.selectOptions(screen.getByLabelText("Theme"), theme);
		expect(document.documentElement.dataset.theme).toBe(theme);
		expect(localStorage.getItem("devex.theme")).toBe(theme);
	}
});
