"use client";

import { useEffect, useRef, useState } from "react";
import {
	FiArrowUpRight,
	FiCheck,
	FiChevronDown,
	FiCode,
	FiCopy,
	FiDownload,
	FiEdit2,
	FiFolder,
	FiHardDrive,
	FiLayers,
	FiMonitor,
	FiMoon,
	FiPlus,
	FiSearch,
	FiSun,
	FiTerminal,
	FiTrash2,
	FiUpload,
	FiX,
} from "react-icons/fi";
import {
	SiCurl,
	SiDebian,
	SiGit,
	SiGo,
	SiPython,
	SiRust,
	SiTmux,
	SiUbuntu,
	SiZsh,
} from "react-icons/si";
import { Account } from "./account";
import {
	type AppName,
	catalog,
	entry,
	examples,
	restore,
	type Setup,
	snapshot,
	storageKey,
	toYaml,
} from "./setups";

const icons = {
	Go: SiGo,
	git: SiGit,
	tmux: SiTmux,
	curl: SiCurl,
	Python: SiPython,
	Rust: SiRust,
	zsh: SiZsh,
	ripgrep: FiSearch,
	wget: FiDownload,
	fzf: FiTerminal,
};
function AppIcon({ name }: { name: AppName }) {
	const Icon = icons[name];
	return (
		<span className={`appIcon ${name}`}>
			<Icon aria-hidden />
		</span>
	);
}

function Header() {
	const [theme, setTheme] = useState("system");
	useEffect(() => {
		setTheme(document.documentElement.dataset.theme ?? "system");
	}, []);
	const Icon =
		theme === "dark" ? FiMoon : theme === "light" ? FiSun : FiMonitor;
	return (
		<header>
			<div className="bar">
				<a className="brand" href="https://devex.sh">
					<FiTerminal aria-hidden />
					DevEx
				</a>
				<nav>
					<a href="/" aria-current="page">
						My setups
					</a>
					<a href="https://registry.devex.sh">
						Registry <FiArrowUpRight />
					</a>
					<a href="https://docs.devex.sh">
						Docs <FiArrowUpRight />
					</a>
				</nav>
				<label className="theme control">
					<Icon />
					<span>{theme}</span>
					<FiChevronDown />
					<select
						aria-label="Theme"
						value={theme}
						onChange={(e) => {
							const value = e.target.value;
							setTheme(value);
							document.documentElement.dataset.theme = value;
							try {
								localStorage.setItem("devex.theme", value);
							} catch {
								/* The current page can still switch themes. */
							}
						}}
					>
						<option value="system">System</option>
						<option value="light">Light</option>
						<option value="dark">Dark</option>
					</select>
				</label>
				<Account />
			</div>
		</header>
	);
}

function saveFile(filename: string, content: string) {
	const url = URL.createObjectURL(
		new Blob([content], { type: "application/octet-stream" }),
	);
	const a = document.createElement("a");
	a.href = url;
	a.download = filename;
	a.click();
	setTimeout(() => {
		URL.revokeObjectURL(url);
	}, 1000);
}

function Preview({ yaml }: { yaml: string }) {
	const [message, setMessage] = useState("");
	async function copy() {
		try {
			await navigator.clipboard.writeText(yaml);
			setMessage("Copied");
		} catch {
			setMessage("Select and copy the text manually.");
		}
	}
	return (
		<section className="preview panel">
			<div className="panelHead">
				<FiCode />
				<h2>config.yaml</h2>
				<button
					type="button"
					className="plain"
					onClick={() => {
						void copy();
					}}
					disabled={!yaml}
					aria-label="Copy YAML"
				>
					<FiCopy /> Copy
				</button>
			</div>
			<span role="status" className="copyResult">
				{message}
			</span>
			{yaml ? (
				<>
					<pre>
						<code>
							{yaml
								.trimEnd()
								.split("\n")
								.map((line, index) => {
									const sep = line.indexOf(":") + 1;
									return (
										<span className="line" key={String(index) + line}>
											<span>{line.slice(0, sep)}</span>
											{line.slice(sep)}
											{"\n"}
										</span>
									);
								})}
						</code>
					</pre>
					<div className="installGuide">
						<h3>How to use this file</h3>
						<ol>
							<li>
								Download the file and open a terminal in the folder it is in.
							</li>
							<li>
								Preview with{" "}
								<code>devex install --config ./config.yaml --dry-run</code>.
							</li>
							<li>
								Install with <code>devex install --config ./config.yaml</code>.
							</li>
						</ol>
						<p>
							This installs the apps above and any tools they need, like{" "}
							<code>mise</code>, from the DevEx catalog. If you changed one of
							these apps in your own config, your version is used. Your config
							and the default install stay as they are.
						</p>
						<p>
							To make this list your default, save it as{" "}
							<code>config.yaml</code> in your DevEx config folder, normally{" "}
							<code>~/.config/devex</code>. A plain <code>devex install</code>{" "}
							then installs these apps instead of DevEx&apos;s default apps. If
							you already have that file, copy the <code>applications</code>{" "}
							list into it instead of replacing it.
						</p>
					</div>
				</>
			) : (
				<p className="empty">Add an application to preview your YAML.</p>
			)}
		</section>
	);
}

type Dialog = "new" | "edit" | "add" | "restore" | "delete";
function revealSetup(button: HTMLButtonElement | null) {
	const list = button?.parentElement;
	if (list && list.scrollWidth > list.clientWidth) {
		button.scrollIntoView({ block: "nearest", inline: "nearest" });
	}
}
function Workspace() {
	const [setups, setSetups] = useState(examples);
	const [index, select] = useState(0);
	const [warning, warn] = useState("");
	const [ready, setReady] = useState(false);
	const [restoreError, setRestoreError] = useState("");
	const [notice, notify] = useState("");
	const [filter, search] = useState("");
	const [modal, show] = useState<Dialog>();
	const [error, setError] = useState("");
	const [backup, setBackup] = useState<Setup[]>([]);
	const dialog = useRef<HTMLDialogElement>(null);
	const file = useRef<HTMLInputElement>(null);
	const lastSave = useRef<string | null>(null);
	const add = useRef<HTMLButtonElement>(null);
	const current = setups[index];
	const status = warning ? "Not saved" : "This browser only";
	function downloadBackup() {
		saveFile("devex-setups.json", snapshot(setups));
	}
	const yaml = current.apps.length ? toYaml(current) : "";
	useEffect(() => {
		try {
			const saved = localStorage.getItem(storageKey);
			if (saved !== null) setSetups(restore(saved));
			lastSave.current = saved;
		} catch {
			warn(
				"Saved data unavailable. Changes stay in memory. Back up before leaving.",
			);
		}
		setReady(true);
	}, []);

	async function persist(next: Setup[], replaceAll: boolean) {
		try {
			await navigator.locks.request(storageKey, () => {
				if (
					!replaceAll &&
					localStorage.getItem(storageKey) !== lastSave.current
				) {
					warn(
						"Another tab changed the saved setups. Back up your edits before reloading.",
					);
					return;
				}
				const data = snapshot(next);
				localStorage.setItem(storageKey, data);
				lastSave.current = data;
				warn("");
				if (replaceAll) notify("Backup restored and saved.");
			});
		} catch {
			warn(
				"Could not save to this browser. Back up your edits before leaving.",
			);
			if (replaceAll) notify("Backup loaded in memory only.");
		}
	}
	function update(next: Setup[], position = index, replaceAll = false) {
		setSetups(next);
		select(position);
		if (!warning || replaceAll) void persist(next, replaceAll);
	}
	function edit(changes: Partial<Setup>) {
		update(setups.map((s, i) => (i === index ? { ...s, ...changes } : s)));
	}
	function open(mode: Dialog) {
		setError("");
		show(mode);
	}
	useEffect(() => {
		if (modal) dialog.current?.showModal();
	}, [modal]);
	function close() {
		dialog.current?.close();
		show(undefined);
	}
	async function readBackup(input: File) {
		setRestoreError("");
		notify("");
		try {
			if (input.size > 256000) throw new Error("Too large");
			setBackup(restore(await input.text()));
			open("restore");
		} catch {
			setRestoreError(
				"Cannot restore this backup. Choose a valid DevEx workspace JSON file.",
			);
		}
	}
	function saveDetails(data: FormData) {
		const name = String(data.get("name")).trim();
		const tags = [
			...new Set(
				String(data.get("tags"))
					.split(",")
					.map((t) => t.trim())
					.filter(Boolean),
			),
		];
		if (
			!name ||
			setups.some(
				(s, i) =>
					(modal === "new" || i !== index) &&
					s.name.toLowerCase() === name.toLowerCase(),
			)
		) {
			setError("Choose a unique setup name.");
			return;
		}
		if (tags.length > 6 || tags.some((t) => !/^[-\w]{1,20}$/.test(t))) {
			setError(
				"Use up to six tags of 1–20 letters, numbers, underscores or hyphens.",
			);
			return;
		}
		if (modal === "new")
			update(
				[...setups, { name, tags, apps: [], platform: current.platform }],
				setups.length,
			);
		else edit({ name, tags });
		search("");
		close();
	}
	const matches = setups
		.map((s, i) => ({ s, i }))
		.filter(({ s }) =>
			[s.name, ...s.tags].some((t) =>
				t.toLowerCase().includes(filter.toLowerCase().trim()),
			),
		);
	const Os = current.platform === "ubuntu" ? SiUbuntu : SiDebian;
	const available = catalog.filter((a) => !current.apps.includes(a.name));
	if (!ready)
		return (
			<p className="empty" role="status">
				Opening workspace…
			</p>
		);
	return (
		<div className="workspace">
			<aside>
				<div className="asideTitle">
					<h2>My setups</h2>
					<button
						type="button"
						onClick={() => {
							open("new");
						}}
						title="New setup"
						aria-label="New setup"
						disabled={setups.length >= 50}
					>
						<FiPlus />
					</button>
				</div>
				<label className="search">
					<FiSearch />
					<input
						type="search"
						placeholder="Search setups or tags"
						aria-label="Search setups or tags"
						value={filter}
						onChange={(e) => {
							search(e.target.value);
						}}
					/>
				</label>
				<div className="library">
					{matches.map(({ s, i }) => (
						<button
							type="button"
							key={s.name}
							ref={i === index ? revealSetup : undefined}
							aria-pressed={i === index}
							onClick={() => {
								select(i);
								notify("");
							}}
						>
							<FiLayers />
							<span>{s.name}</span>
							<small>{s.apps.length}</small>
						</button>
					))}
					{!matches.length && <p>No matching setups.</p>}
				</div>
				<div className="storage">
					<h3>
						<FiHardDrive /> {status}
					</h3>
					<p>
						Clearing site data removes your setups. Keep a backup and leave
						secrets out.
					</p>
					<button type="button" className="plain" onClick={downloadBackup}>
						<FiDownload /> Back up all
					</button>
					<button
						type="button"
						className="plain"
						onClick={() => {
							file.current?.click();
						}}
					>
						<FiUpload /> Restore
					</button>
					{restoreError && <div role="alert">{restoreError}</div>}
					<input
						ref={file}
						hidden
						aria-label="Backup file"
						type="file"
						accept=".json"
						onChange={(e) => {
							const input = e.target.files?.[0];
							e.target.value = "";
							if (input) void readBackup(input);
						}}
					/>
				</div>
			</aside>
			<main>
				<div className="crumb">
					<FiFolder /> My setups <span>/</span> <strong>{current.name}</strong>
					<span className="local">
						<FiHardDrive />
						{status}
					</span>
				</div>
				{warning && (
					<div className="saveWarning" role="alert">
						{warning}
						<button type="button" onClick={downloadBackup}>
							<FiDownload /> Back up all
						</button>
					</div>
				)}
				<div className="heading">
					<h1>{current.name}</h1>
					<button
						type="button"
						className="plain"
						title="Edit setup"
						aria-label="Edit setup"
						onClick={() => {
							open("edit");
						}}
					>
						<FiEdit2 />
					</button>
					<button
						type="button"
						className="primary"
						aria-label="Download config.yaml"
						onClick={() => {
							saveFile("config.yaml", yaml);
						}}
						disabled={!yaml}
					>
						<FiDownload />{" "}
						<span>
							<span className="downloadVerb">Download </span>config.yaml
						</span>
					</button>
				</div>
				<div className="meta">
					<label className="control os">
						<Os />
						{current.platform === "ubuntu" ? "Ubuntu" : "Debian"}
						<FiChevronDown />
						<select
							aria-label="Target platform"
							value={current.platform}
							onChange={(e) => {
								edit({
									platform: e.target.value === "ubuntu" ? "ubuntu" : "debian",
								});
							}}
						>
							<option value="ubuntu">Ubuntu</option>
							<option value="debian">Debian</option>
						</select>
					</label>
					{current.tags.map((t) => (
						<span className="tag" key={t}>
							{t}
						</span>
					))}
				</div>
				<div className="columns">
					<section className="panel apps">
						<div className="panelHead">
							<h2>Applications</h2>
							<span className="count">{current.apps.length}</span>
							<button
								type="button"
								ref={add}
								disabled={!available.length}
								onClick={() => {
									open("add");
								}}
							>
								<FiPlus /> Add app
							</button>
						</div>
						{current.apps.map((name) => {
							const item = entry(name);
							return (
								<div key={name} className="row">
									<AppIcon name={name} />
									<div>
										<strong>{name}</strong>
										<small>{item.description}</small>
									</div>
									<span className="provider">{item.provider}</span>
									<button
										type="button"
										className="plain"
										aria-label={`Remove ${name}`}
										onClick={() => {
											edit({ apps: current.apps.filter((a) => a !== name) });
											notify(`${name} removed.`);
											requestAnimationFrame(() => {
												add.current?.focus();
											});
										}}
									>
										<FiX />
									</button>
								</div>
							);
						})}
						{!current.apps.length && (
							<p className="empty">Choose Add app to start this setup.</p>
						)}
					</section>
					<Preview key={yaml + current.name} yaml={yaml} />
				</div>
				<div className="footer">
					<span role="status">{notice}</span>
					<button
						type="button"
						className="plain"
						disabled={setups.length === 1}
						onClick={() => {
							open("delete");
						}}
					>
						<FiTrash2 /> Delete setup
					</button>
				</div>
			</main>
			<dialog
				ref={dialog}
				aria-labelledby="title"
				onCancel={() => {
					show(undefined);
				}}
			>
				<div className="panelHead">
					<h2 id="title">
						{modal &&
							{
								new: "New setup",
								edit: "Edit setup",
								add: "Add applications",
								restore: "Restore backup?",
								delete: "Delete setup?",
							}[modal]}
					</h2>
					<button
						type="button"
						className="plain"
						aria-label="Close"
						onClick={close}
					>
						<FiX />
					</button>
				</div>
				{modal === "add" && (
					<div className="picker">
						{catalog.map(({ name, description }) => {
							const added = current.apps.includes(name);
							return (
								<button
									key={name}
									type="button"
									aria-pressed={added}
									onClick={() => {
										edit({
											apps: added
												? current.apps.filter((n) => n !== name)
												: [...current.apps, name],
										});
									}}
								>
									<AppIcon name={name} />
									<span>
										{name}
										<small>{description}</small>
									</span>
									{added ? <FiCheck /> : <FiPlus />}
								</button>
							);
						})}
						<button className="primary" type="button" onClick={close}>
							Done
						</button>
					</div>
				)}
				{(modal === "edit" || modal === "new") && (
					<form
						onSubmit={(e) => {
							e.preventDefault();
							saveDetails(new FormData(e.currentTarget));
						}}
					>
						<label>
							Setup name
							<input
								name="name"
								required
								maxLength={60}
								defaultValue={modal === "edit" ? current.name : ""}
							/>
						</label>
						<label>
							Tags, separated by commas
							<input
								name="tags"
								maxLength={132}
								defaultValue={modal === "edit" ? current.tags.join(", ") : ""}
							/>
						</label>
						{error && <p role="alert">{error}</p>}
						<button type="submit" className="primary">
							{modal === "new" ? "Create setup" : "Save changes"}
						</button>
					</form>
				)}
				{modal === "restore" && (
					<div className="confirm">
						<p>
							Replace all {setups.length} setups with {backup.length} from this
							backup? This overwrites all setups saved in this browser,
							including changes from other tabs.
						</p>
						<button type="button" onClick={downloadBackup}>
							<FiDownload />
							Back up current setups
						</button>
						<button type="button" onClick={close}>
							Cancel
						</button>
						<button
							className="danger"
							type="button"
							onClick={() => {
								update(backup, 0, true);
								search("");
								close();
							}}
						>
							Replace all setups
						</button>
					</div>
				)}
				{modal === "delete" && (
					<div className="confirm">
						<p>
							Remove “{current.name}” from this browser? This cannot be undone.
						</p>
						<button
							type="button"
							onClick={() => {
								update(
									setups.filter((_, i) => i !== index),
									0,
								);
								search("");
								notify("Setup deleted.");
								close();
							}}
						>
							Confirm deletion
						</button>
					</div>
				)}
			</dialog>
		</div>
	);
}
export default function Page() {
	return (
		<>
			<Header />
			<Workspace />
		</>
	);
}
