package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
	"github.com/jameswlane/devex/packages/plugin-sdk/settingsfile"
	"howett.net/plist"
)

// spotlightPrivacyPlist holds the startup disk's Spotlight Privacy list. It is
// owned by root, so reading and changing it needs administrator rights.
const spotlightPrivacyPlist = "/System/Volumes/Data/.Spotlight-V100/VolumeConfiguration.plist"

// spotlightPendingFile exists from before the Privacy list changes until mds
// restarted, so the next run does a restart that failed or never happened. It
// holds the list's owner and mode, which plutil replaces. macOS empties /var/run
// at startup, when mds reads the list anyway, and only root can write there.
const spotlightPendingFile = "/var/run/devex-spotlight-restart"

const spotlightService = "com.apple.metadata.mds"

// dataVolumePrefix is the path of the startup disk's data volume. Spotlight
// only honors exclusions written as the firmlinked path (/Users/...), so this
// prefix is removed from configured paths.
const dataVolumePrefix = "/System/Volumes/Data"

// SpotlightConfig is the `spotlight:` section of system/macos/config.yaml.
//
// Indexing turns indexing on (true) or off (false) for each listed volume
// mount point. Exclude adds directories on the startup disk to the Spotlight
// Privacy list. Volumes and exclusions that are not listed are left alone.
type SpotlightConfig struct {
	Indexing map[string]*bool `yaml:"indexing"`
	Exclude  []string         `yaml:"exclude"`
}

type spotlightOptions struct {
	apply      bool
	dryRun     bool
	configPath string
	restore    string
}

// spotlightRecord lists what one apply changed, so --restore can undo exactly
// that and nothing else.
type spotlightRecord struct {
	Version int `json:"version"`
	// Indexing maps each volume DevEx switched to its previous state.
	Indexing map[string]*bool `json:"indexing,omitempty"`
	// VolumeUUIDs maps each switched volume's mount path to its VolumeUUID so
	// --restore only switches back the same volume.
	VolumeUUIDs map[string]string `json:"volume_uuids,omitempty"`
	// Excluded lists the directories DevEx added to the Privacy list.
	Excluded []string `json:"excluded,omitempty"`
}

// spotlightScript applies a list of operations as root in one authorization:
//
//	index <volume> on|off <uuid>  fail if another volume is mounted there by
//	                              now ("-" skips that check), then switch
//	                              indexing with mdutil -i unless it matches
//	exclude <path>                add path to the Privacy list unless present
//	include <path>                remove path from the Privacy list if present
//
// It restarts mds only when the Privacy list changed, now or in an earlier run
// whose restart failed, because mds reads the list when it starts. It then
// checks that the changes survived the restart and applies them again if mds
// saved an old copy over them. Entries are matched by value: mds reorders the
// list.
// Each change in effect at the end prints one "DEVEX_SPOTLIGHT <op> <arg>"
// line. The
// work runs in a subshell and the script itself always succeeds, printing
// "DEVEX_SPOTLIGHT exit <status>" last: the macOS authorization adapter
// drops a failed command's stdout, and the change lines are needed for the
// restore record even after a failure.
const spotlightScript = `plist=$1
pending=$2
shift 2
(
set -u -f
pl=/usr/bin/plutil
changed=0
loaded=0
err=
added=
removed=
nl='
'
oldifs=$IFS
# load reads the Privacy list's owner once, before the first change to it. A
# run that did not finish may have left another owner; it recorded the right one.
load() {
	[ "$loaded" = 1 ] && return 0
	[ -f "$plist" ] || { printf '%s\n' "$plist does not exist"; exit 1; }
	saved=$(/bin/cat "$pending" 2>/dev/null)
	case $saved in
	[0-9]*:[0-9]*" "[0-7]*)
		owner=${saved% *}
		mode=${saved#* }
		;;
	*)
		owner=$(/usr/bin/stat -f %u:%g "$plist") && mode=$(/usr/bin/stat -f %Lp "$plist") || { printf '%s\n' "read the owner of $plist failed"; exit 1; }
		;;
	esac
	loaded=1
}
# mark records, before the list changes, that mds has to restart.
mark() {
	printf '%s\n' "$owner $mode" >"$pending" || { err="record the mds restart in $pending failed"; return 1; }
	changed=1
}
# restart_mds makes mds read the list. System Integrity Protection refuses
# launchctl kickstart even to root, but not a signal, after which launchd starts
# mds again. After quick repeats launchd waits a while first, so mds may also be
# down already; it then reads the list when it starts.
restart_mds() {
	if ! /bin/launchctl kickstart -k system/com.apple.metadata.mds 2>/dev/null; then
		old=$(/usr/bin/pgrep -x mds)
		[ -z "$old" ] || /usr/bin/killall mds || return 1
		tries=0
		until new=$(/usr/bin/pgrep -x mds) && [ "$new" != "$old" ]; do
			tries=$((tries + 1))
			[ "$tries" -ge 60 ] && { printf '%s\n' "mds did not start again"; return 1; }
			sleep 1
		done
	fi
	/bin/rm -f "$pending"
}
# find_index prints the index of $1 and returns 0, returns 1 when absent and
# 2 when the list cannot be read.
find_index() {
	if ! n=$($pl -extract Exclusions raw -expect array -o - "$plist" 2>/dev/null); then
		# Exclusions exists but is not an array, or the file is unreadable.
		$pl -extract Exclusions raw -o /dev/null "$plist" >/dev/null 2>&1 && return 2
		$pl -lint "$plist" >/dev/null 2>&1 || return 2
		return 1
	fi
	case $n in '' | *[!0-9]*) return 2 ;; esac
	i=0
	while [ "$i" -lt "$n" ]; do
		v=$($pl -extract "Exclusions.$i" raw -o - "$plist") || return 2
		if [ "$v" = "$1" ]; then
			printf '%s\n' "$i"
			return 0
		fi
		i=$((i + 1))
	done
	return 1
}
# add_entry and remove_entry change the list and, once a write succeeded,
# remember it, so finish can check that it survived the mds restart and
# report it. On failure they set err and return 1.
add_entry() {
	mark || return 1
	if ! $pl -extract Exclusions raw -o - "$plist" >/dev/null 2>&1; then
		$pl -insert Exclusions -array "$plist" || { err="create the Privacy list failed"; return 1; }
	fi
	$pl -insert Exclusions -string "$1" -append "$plist" || { err="add $1 to the Privacy list failed"; return 1; }
	case $nl$added in *"$nl$1$nl"*) ;; *) added=$added$1$nl ;; esac
}
remove_entry() {
	while :; do
		i=$(find_index "$1")
		rc=$?
		[ "$rc" = 1 ] && return 0
		[ "$rc" = 0 ] || { err="read the Privacy list failed"; return 1; }
		mark || return 1
		$pl -remove "Exclusions.$i" "$plist" || { err="remove $1 from the Privacy list failed"; return 1; }
		case $nl$removed in *"$nl$1$nl"*) ;; *) removed=$removed$1$nl ;; esac
	done
}
# kept returns 0 when every change is still in the list, 1 when one is gone
# and 2 when the list cannot be read. An mds that was still starting when the
# list changed can save its old copy over it.
kept() {
	IFS=$nl
	for path in $added; do
		find_index "$path" >/dev/null
		rc=$?
		[ "$rc" = 0 ] || { IFS=$oldifs; return "$rc"; }
	done
	for path in $removed; do
		find_index "$path" >/dev/null
		rc=$?
		[ "$rc" = 1 ] || { IFS=$oldifs; [ "$rc" = 0 ] && return 1; return 2; }
	done
	IFS=$oldifs
	return 0
}
reapply() {
	IFS=$nl
	for path in $added; do
		find_index "$path" >/dev/null || add_entry "$path" || { IFS=$oldifs; return 1; }
	done
	for path in $removed; do
		remove_entry "$path" || { IFS=$oldifs; return 1; }
	done
	IFS=$oldifs
}
# report prints one line per change that is in effect now, so the restore
# record never lists an exclusion that mds dropped. An unreadable list counts
# as changed: undoing a change that is not there does nothing.
report() {
	missing=0
	IFS=$nl
	for path in $added; do
		find_index "$path" >/dev/null
		rc=$?
		[ "$rc" = 1 ] && missing=1
		[ "$rc" = 1 ] || printf '%s\n' "DEVEX_SPOTLIGHT excluded $path"
	done
	for path in $removed; do
		if find_index "$path" >/dev/null; then
			missing=1
		else
			printf '%s\n' "DEVEX_SPOTLIGHT included $path"
		fi
	done
	IFS=$oldifs
}
# read_state sets current to on or off for volume $1, or to empty when
# mdutil -s reports neither. It skips the header line, which names the
# volume, and re-reads for a few seconds: right after mds restarts or the
# state is switched, mdutil reports a transitioning or unknown state. With
# $2 it also waits until the state becomes $2.
read_state() {
	tries=0
	while :; do
		current=
		state=$(/usr/bin/mdutil -s "$1" 2>&1 | /usr/bin/sed 1d)
		case $state in
		*"Indexing enabled."*) current=on ;;
		*"Indexing disabled."* | *"Indexing and searching disabled."*) current=off ;;
		esac
		tries=$((tries + 1))
		if [ -n "$current" ] && [ "${2:-$current}" = "$current" ]; then
			return 0
		fi
		[ "$tries" -ge 20 ] && return 0
		sleep 1
	done
}
# same_volume returns 0 when the volume at $1 has the UUID $2. The disk may have
# been swapped while the administrator prompt was open.
same_volume() {
	[ "$2" = - ] && return 0
	mount=$1
	[ "$mount" = / ] && mount=/System/Volumes/Data
	[ "$(/usr/sbin/diskutil info -plist "$mount" | $pl -extract VolumeUUID raw -o - -)" = "$2" ]
}
finish() {
	[ "$changed" = 1 ] || return 0
	failed=
	attempt=1
	while :; do
		# plutil rewrites the file as root:wheel; mds owns it as _mds_stores.
		if ! /usr/sbin/chown "$owner" "$plist" || ! /bin/chmod "$mode" "$plist"; then
			failed="restore the owner of $plist failed"
			break
		fi
		if ! restart_mds; then
			failed="restart mds failed; the Privacy list changed but Spotlight reads it only after a restart; run the command again to retry, or restart the Mac"
			break
		fi
		check=0
		rc=0
		while [ "$check" -lt 3 ] && sleep 2; do
			kept
			rc=$?
			[ "$rc" = 0 ] || break
			check=$((check + 1))
		done
		if [ "$check" = 3 ]; then
			printf '%s\n' "DEVEX_SPOTLIGHT restarted mds"
			break
		fi
		[ "$rc" = 2 ] && { failed="read the Privacy list failed"; break; }
		[ "$attempt" -ge 3 ] && { failed="mds kept replacing the Privacy list after $attempt restarts; run the command again"; break; }
		attempt=$((attempt + 1))
		if ! reapply; then
			# Leave what was written readable by mds, and let it load it.
			failed=$err
			/usr/sbin/chown "$owner" "$plist"
			/bin/chmod "$mode" "$plist"
			restart_mds
			break
		fi
	done
	report
	if [ -z "$failed" ] && [ "$missing" = 1 ]; then
		failed="mds dropped a Privacy list change after restarting; run the command again"
	fi
	[ -z "$failed" ] || { printf '%s\n' "$failed"; exit 1; }
}
trap finish EXIT
if [ -f "$pending" ]; then
	load
	changed=1
fi
while [ $# -gt 0 ]; do
	op=$1
	shift
	case $op in
	index)
		read_state "$1"
		[ -n "$current" ] || { printf '%s\n' "read the indexing state of $1 failed: $state"; exit 1; }
		same_volume "$1" "$3" || { printf '%s\n' "another volume is mounted at $1 now; it was left unchanged"; exit 1; }
		if [ "$current" = "$2" ]; then
			printf '%s\n' "DEVEX_SPOTLIGHT index-same $1"
		else
			/usr/bin/mdutil -i "$2" "$1" >/dev/null || { printf '%s\n' "mdutil -i $2 $1 failed"; exit 1; }
			# mdutil can report success and leave the state unchanged, for
			# example for a disk image on macOS 15.
			read_state "$1" "$2"
			if [ -z "$current" ]; then
				# Record it: mdutil may have switched it.
				printf '%s\n' "DEVEX_SPOTLIGHT index-$2 $1"
				printf '%s\n' "could not confirm indexing of $1 after mdutil -i $2: $state"
				exit 1
			fi
			[ "$current" = "$2" ] || { printf '%s\n' "macOS kept indexing of $1 $current after mdutil -i $2: $state"; exit 1; }
			printf '%s\n' "DEVEX_SPOTLIGHT index-$2 $1"
		fi
		shift 3
		;;
	exclude)
		load
		find_index "$1" >/dev/null
		rc=$?
		if [ "$rc" = 0 ]; then
			printf '%s\n' "DEVEX_SPOTLIGHT present $1"
		elif [ "$rc" = 1 ]; then
			add_entry "$1" || { printf '%s\n' "$err"; exit 1; }
		else
			printf '%s\n' "read the Privacy list failed"
			exit 1
		fi
		shift
		;;
	include)
		load
		remove_entry "$1" || { printf '%s\n' "$err"; exit 1; }
		shift
		;;
	*)
		printf '%s\n' "unknown operation $op"
		exit 1
		;;
	esac
done
) 2>&1
printf '%s\n' "DEVEX_SPOTLIGHT exit $?"
`

const spotlightMarker = "DEVEX_SPOTLIGHT "

// noVolumeUUID stands for a volume whose UUID could not be read.
const noVolumeUUID = "-"

func (p *SystemSetupPlugin) handleSpotlight(ctx context.Context, cc *sdk.CommandContext, items []SystemItem, settings SystemSettings) ([]sdk.Result, error) {
	opts, err := resolveSpotlightOptions(cc, items, settings)
	if err != nil {
		return nil, err
	}
	if p.platform() != "darwin" {
		return nil, fmt.Errorf("spotlight configuration is only available on macOS")
	}
	identity, err := sdk.NewPrivilegeResolver().ResolveUser(nil)
	if err != nil {
		return nil, fmt.Errorf("resolve user: %w", err)
	}
	paths := sdk.PathsForHome(identity.HomeDir)

	if opts.restore != "" {
		return p.restoreSpotlight(ctx, opts.restore, opts.dryRun)
	}

	node, source, err := loadMacOSSection(opts.configPath, paths, "spotlight", []string{"indexing", "exclude"})
	if err != nil {
		return nil, err
	}
	if node == nil {
		fmt.Printf("No Spotlight configuration found. Add a spotlight: section to %s\n", userMacOSConfigPath(paths))
		return []sdk.Result{{Item: "spotlight", Status: sdk.StatusSkipped}}, nil
	}
	var cfg SpotlightConfig
	if err := node.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("parse spotlight section in %s: %w", source, err)
	}
	fmt.Printf("Spotlight configuration: %s\n", source)

	ops, err := p.planSpotlight(ctx, &cfg, identity.HomeDir)
	if err != nil {
		return nil, fmt.Errorf("invalid spotlight configuration in %s: %w", source, err)
	}
	pending := p.spotlightRestartPending()
	if pending {
		fmt.Println("\n⚠ Spotlight did not restart after an earlier change to its Privacy list, so it may still use the old list")
	}
	if len(ops) == 0 && !pending {
		fmt.Println("\n✓ Spotlight already matches the configuration")
		return []sdk.Result{{Item: "spotlight", Status: sdk.StatusAlreadyInstalled}}, nil
	}
	if opts.dryRun {
		fmt.Println("\nDry run: Spotlight was not changed")
		return []sdk.Result{{Item: "spotlight", Status: sdk.StatusPlanned}}, nil
	}
	if !opts.apply {
		hint := "devex plugin run system-setup spotlight --apply"
		if opts.configPath != "" {
			hint += " --config " + shellQuote(opts.configPath)
		}
		fmt.Printf("\nTo apply these changes (needs administrator rights), run: %s\n", hint)
		return []sdk.Result{{Item: "spotlight", Status: sdk.StatusPlanned}}, nil
	}

	// Reserve the record first, so no change is made that cannot be undone.
	backup, err := writeSpotlightRecord(paths, "", spotlightRecord{Version: 1})
	if err != nil {
		return nil, err
	}
	done, runErr := p.runSpotlightOps(ctx, ops)
	// Record what changed even after a failure, so --restore can undo it.
	applied := spotlightRecord{Version: 1, Indexing: map[string]*bool{}, VolumeUUIDs: map[string]string{}}
	var changes []sdk.Change
	restarted := false
	for _, change := range done {
		switch change.op {
		case "index-on", "index-off":
			previous := change.op == "index-off"
			applied.Indexing[change.arg] = &previous
			if uuid := ops[slices.Index(ops, change.arg)+2]; uuid != noVolumeUUID {
				applied.VolumeUUIDs[change.arg] = uuid
			}
			changes = append(changes, sdk.Change{Kind: "spotlight", Action: change.op, Name: change.arg})
		case "excluded":
			applied.Excluded = append(applied.Excluded, change.arg)
			changes = append(changes, sdk.Change{Kind: "spotlight", Action: "exclude", Name: change.arg})
		case "present":
			fmt.Printf("✓ %s is already excluded\n", change.arg)
		case "restarted":
			restarted = true
		}
	}
	if len(applied.Indexing) == 0 && len(applied.Excluded) == 0 {
		_ = os.Remove(backup)
		if runErr != nil {
			return nil, runErr
		}
		// Without a change of its own, a run restarts mds only for an earlier one.
		if restarted {
			fmt.Println("\n✓ Spotlight restarted and now uses its current Privacy list")
			return []sdk.Result{{Item: "spotlight", Status: sdk.StatusInstalled, Changes: []sdk.Change{spotlightRestartChange}}}, nil
		}
		fmt.Println("\n✓ Spotlight already matches the configuration")
		return []sdk.Result{{Item: "spotlight", Status: sdk.StatusAlreadyInstalled}}, nil
	}
	if _, err := writeSpotlightRecord(paths, backup, applied); err != nil {
		// Print the record so the changes can still be undone by hand.
		if data, marshalErr := json.Marshal(applied); marshalErr == nil {
			fmt.Printf("Save this as a .json file and pass it to --restore: %s\n", data)
		}
		return nil, errors.Join(runErr, err)
	}
	if runErr != nil {
		return nil, fmt.Errorf("%w (changes made so far are recorded in %s)", runErr, backup)
	}
	changes = append(changes, sdk.Change{Kind: "file", Action: "create", Name: backup})
	fmt.Printf("\n✓ Spotlight updated. Restore with: devex plugin run system-setup spotlight --restore %s\n", backup)
	return []sdk.Result{{
		Item:    "spotlight",
		Status:  sdk.StatusInstalled,
		Changes: changes,
	}}, nil
}

func resolveSpotlightOptions(cc *sdk.CommandContext, items []SystemItem, settings SystemSettings) (spotlightOptions, error) {
	if len(items) > 0 {
		return spotlightOptions{}, fmt.Errorf("spotlight takes no positional arguments")
	}
	return spotlightOptions{
		apply:      settings.Apply,
		dryRun:     settings.DryRun || (cc != nil && cc.Options.DryRun),
		configPath: settings.Config,
		restore:    settings.Restore,
	}, nil
}

func (p *SystemSetupPlugin) describeSpotlight(ctx context.Context, cc *sdk.CommandContext, items []SystemItem, settings SystemSettings) (sdk.Description, error) {
	opts, err := resolveSpotlightOptions(cc, items, settings)
	if err != nil {
		return sdk.Description{}, err
	}
	if p.platform() != "darwin" {
		return sdk.Description{}, fmt.Errorf("spotlight configuration is only available on macOS")
	}
	identity, err := sdk.NewPrivilegeResolver().ResolveUser(nil)
	if err != nil {
		return sdk.Description{}, fmt.Errorf("resolve user: %w", err)
	}
	paths := sdk.PathsForHome(identity.HomeDir)
	desc := sdk.Description{
		SchemaVersion: sdk.DescriptionSchemaVersion,
		Plugin:        p.Info().Name,
		Command:       "spotlight",
		Actions:       []sdk.PlannedAction{},
	}
	if opts.restore != "" {
		desc.Actions = append(desc.Actions, sdk.PlannedAction{
			Kind:   sdk.ActionFile,
			Target: spotlightPrivacyPlist,
			Scope:  sdk.ScopeSystem,
			Detail: fmt.Sprintf("Restore Spotlight settings from %s", opts.restore),
		})
		return desc, nil
	}
	node, source, err := loadMacOSSection(opts.configPath, paths, "spotlight", []string{"indexing", "exclude"})
	if err != nil {
		return sdk.Description{}, err
	}
	if node == nil {
		desc.AlreadySatisfied = true
		desc.Notes = append(desc.Notes, fmt.Sprintf("No Spotlight configuration found in %s", userMacOSConfigPath(paths)))
		return desc, nil
	}
	var cfg SpotlightConfig
	if err := node.Decode(&cfg); err != nil {
		return sdk.Description{}, fmt.Errorf("parse spotlight section in %s: %w", source, err)
	}
	ops, err := p.planSpotlight(ctx, &cfg, identity.HomeDir)
	if err != nil {
		return sdk.Description{}, fmt.Errorf("invalid spotlight configuration in %s: %w", source, err)
	}
	if p.spotlightRestartPending() {
		desc.Actions = append(desc.Actions, sdk.PlannedAction{
			Kind:   sdk.ActionService,
			Target: spotlightService,
			Scope:  sdk.ScopeSystem,
			Detail: "Restart Spotlight so it reads its current Privacy list",
		})
	}
	for i := 0; i < len(ops); {
		switch ops[i] {
		case "index":
			if i+3 < len(ops) {
				desc.Actions = append(desc.Actions, sdk.PlannedAction{
					Kind:   sdk.ActionShell,
					Target: ops[i+1],
					Scope:  sdk.ScopeSystem,
					Detail: fmt.Sprintf("Set Spotlight indexing %s on %s", ops[i+2], ops[i+1]),
				})
				i += 4
			} else {
				i++
			}
		case "exclude":
			if i+1 < len(ops) {
				desc.Actions = append(desc.Actions, sdk.PlannedAction{
					Kind:   sdk.ActionFile,
					Target: ops[i+1],
					Scope:  sdk.ScopeSystem,
					Detail: fmt.Sprintf("Exclude %s from Spotlight indexing", ops[i+1]),
				})
				i += 2
			} else {
				i++
			}
		default:
			i++
		}
	}
	if len(desc.Actions) == 0 {
		desc.AlreadySatisfied = true
	}
	return desc, nil
}

// planSpotlight validates the configuration, prints the plan and returns the
// operations to run.
func (p *SystemSetupPlugin) planSpotlight(ctx context.Context, cfg *SpotlightConfig, home string) ([]string, error) {
	var ops []string

	volumes := make([]string, 0, len(cfg.Indexing))
	for volume := range cfg.Indexing {
		volumes = append(volumes, volume)
	}
	slices.Sort(volumes)
	if len(volumes) > 0 {
		fmt.Println("\nIndexing:")
	}
	for _, volume := range volumes {
		if !filepath.IsAbs(volume) || filepath.Clean(volume) != volume || strings.ContainsAny(volume, "\x00\r\n") {
			return nil, fmt.Errorf("indexing volume %q must be a clean absolute mount point such as /", volume)
		}
		if cfg.Indexing[volume] == nil {
			return nil, fmt.Errorf("indexing volume %s needs true or false", volume)
		}
		enabled, err := p.spotlightIndexing(ctx, volume)
		if err != nil {
			return nil, err
		}
		want := *cfg.Indexing[volume]
		if enabled == want {
			fmt.Printf("  ✓ %s: %s\n", volume, onOff(enabled))
			continue
		}
		fmt.Printf("  %s: %s → %s\n", volume, onOff(enabled), onOff(want))
		uuid, err := p.volumeUUID(ctx, volume)
		if err != nil {
			fmt.Printf("  ⚠ Could not read the volume UUID of %s, so --restore will not switch it back: %v\n", volume, err)
			uuid = noVolumeUUID
		}
		ops = append(ops, "index", volume, onOff(want), uuid)
	}

	excludes, err := p.normalizeSpotlightExcludes(cfg.Exclude, home)
	if err != nil {
		return nil, err
	}
	if len(cfg.Exclude) > 0 {
		fmt.Println("\nExcluded from indexing (Spotlight Privacy):")
	}
	for _, path := range excludes {
		fmt.Printf("  %s\n", path)
		ops = append(ops, "exclude", path)
	}
	if len(excludes) > 0 {
		fmt.Println("  Directories already in the list are left as they are; checking the list needs administrator rights.")
	}
	return ops, nil
}

// normalizeSpotlightExcludes expands ~, cleans paths and drops the data
// volume prefix. Missing directories are skipped with a warning.
func (p *SystemSetupPlugin) normalizeSpotlightExcludes(list []string, home string) ([]string, error) {
	out := []string{}
	for _, item := range list {
		path := item
		if path == "~" || strings.HasPrefix(path, "~/") {
			path = filepath.Join(home, strings.TrimPrefix(path, "~"))
		}
		if !filepath.IsAbs(path) {
			return nil, fmt.Errorf("exclude entry %q must be an absolute path or start with ~/", item)
		}
		if strings.ContainsAny(path, "\x00\r\n") {
			return nil, fmt.Errorf("exclude entry %q contains a control character", item)
		}
		path = filepath.Clean(path)
		if rest, ok := strings.CutPrefix(path, dataVolumePrefix); ok && (rest == "" || strings.HasPrefix(rest, "/")) {
			path = rest
		}
		if path == "" || path == "/" {
			return nil, fmt.Errorf("exclude entry %q would exclude the whole startup disk; turn indexing off under indexing: instead", item)
		}
		if slices.Contains(out, path) {
			return nil, fmt.Errorf("%s is listed twice in exclude", path)
		}
		info, err := os.Stat(path)
		if errors.Is(err, os.ErrNotExist) {
			fmt.Printf("  ⚠ Skipping %s: it does not exist\n", path)
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("check %s: %w", path, err)
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("exclude entry %s is not a directory", path)
		}
		mount, err := p.mountOf(path)
		if err != nil {
			return nil, fmt.Errorf("find the volume of %s: %w", path, err)
		}
		if mount != "/" && mount != dataVolumePrefix {
			return nil, fmt.Errorf("%s is on %s; only directories on the startup disk can be excluded", path, mount)
		}
		out = append(out, path)
	}
	return out, nil
}

// spotlightIndexing reads a volume's indexing state with mdutil -s, which
// needs no administrator rights.
// Right after mds restarts, mdutil -s reports a transitioning or unknown
// state for a few seconds, so an unrecognized state is read again.
func (p *SystemSetupPlugin) spotlightIndexing(ctx context.Context, volume string) (bool, error) {
	if mount, err := p.mountOf(volume); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, fmt.Errorf("indexing volume %s does not exist", volume)
		}
		return false, fmt.Errorf("find the volume of %s: %w", volume, err)
	} else if mount != volume {
		return false, fmt.Errorf("indexing volume %s is not a volume mount point; use / or /Volumes/<name>", volume)
	}
	wait := p.dockSettle
	if wait == 0 {
		wait = time.Second
	}
	for attempt := 1; ; attempt++ {
		out, err := p.combinedOutput(ctx, "mdutil", "-s", volume)
		text := strings.TrimSpace(string(out))
		if err != nil {
			return false, fmt.Errorf("read the indexing state of %s with mdutil -s: %w", volume, err)
		}
		enabled, parseErr := parseMdutilStatus(volume, text)
		if parseErr == nil || attempt == spotlightStatusAttempts {
			return enabled, parseErr
		}
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-time.After(wait):
		}
	}
}

const spotlightStatusAttempts = 15

func parseMdutilStatus(volume, text string) (bool, error) {
	// The first line names the volume, which may contain any of the words.
	_, status, _ := strings.Cut(text, "\n")
	switch {
	case strings.Contains(status, "Indexing enabled."):
		return true, nil
	case strings.Contains(status, "Indexing disabled."), strings.Contains(status, "Indexing and searching disabled."):
		return false, nil
	default:
		return false, fmt.Errorf("unexpected mdutil -s output for %s: %q", volume, text)
	}
}

type spotlightChange struct{ op, arg string }

var spotlightRestartChange = sdk.Change{Kind: "service", Action: "restart", Name: spotlightService}

func (p *SystemSetupPlugin) spotlightRestartPending() bool {
	return markerPresent(p.spotlightPending)
}

// runSpotlightOps runs the operations as root in one authorization and
// returns the changes the script reported, even when it failed part way.
func (p *SystemSetupPlugin) runSpotlightOps(ctx context.Context, ops []string) ([]spotlightChange, error) {
	args := append([]string{"-c", spotlightScript, "devex-spotlight", spotlightPrivacyPlist, p.spotlightPending}, ops...)
	var stdout, stderr bytes.Buffer
	err := sdk.RunOperation(ctx, sdk.ExecutionRequest{Privilege: sdk.OperationPrivilege{Scope: sdk.ScopeSystem}, Name: "/bin/sh", Args: args}, sdk.OperationIO{Stdout: &stdout, Stderr: &stderr})
	all := parseSpotlightChanges(stdout.String())
	var changes []spotlightChange
	status := ""
	for _, change := range all {
		if change.op == "exit" {
			status = change.arg
			continue
		}
		changes = append(changes, change)
	}
	if err != nil {
		var auth *sdk.AuthorizationError
		if errors.As(err, &auth) {
			return changes, fmt.Errorf("spotlight changes need administrator rights; approve the macOS prompt or run in a session that can use sudo: %w", err)
		}
		return changes, fmt.Errorf("change Spotlight settings: %w%s", err, spotlightDetail(stdout.String()+stderr.String()))
	}
	switch status {
	case "0":
		return changes, nil
	case "":
		return changes, fmt.Errorf("change Spotlight settings: the script reported no result%s", spotlightDetail(stdout.String()+stderr.String()))
	default:
		return changes, fmt.Errorf("change Spotlight settings: exit status %s%s", status, spotlightDetail(stdout.String()))
	}
}

// spotlightDetail returns the script's messages other than report lines.
func spotlightDetail(out string) string {
	var lines []string
	for _, line := range strings.FieldsFunc(out, func(r rune) bool { return r == '\n' || r == '\r' }) {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, spotlightMarker) {
			lines = append(lines, line)
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return ": " + strings.Join(lines, "; ")
}

// parseSpotlightChanges reads the script's report lines. AppleScript's do
// shell script returns line breaks as \r, so both separators are accepted.
func parseSpotlightChanges(out string) []spotlightChange {
	var changes []spotlightChange
	for _, line := range strings.FieldsFunc(out, func(r rune) bool { return r == '\n' || r == '\r' }) {
		rest, ok := strings.CutPrefix(line, spotlightMarker)
		if !ok {
			continue
		}
		op, arg, _ := strings.Cut(rest, " ")
		changes = append(changes, spotlightChange{op: op, arg: arg})
	}
	return changes
}

// writeSpotlightRecord writes record to path, or to a new file in the
// backup directory when path is empty, and returns the path.
func writeSpotlightRecord(paths sdk.Paths, path string, record spotlightRecord) (string, error) {
	if path == "" {
		dir := filepath.Join(paths.Backups(), "system")
		if err := settingsfile.MakeBackupDir(dir, true); err != nil {
			return "", fmt.Errorf("create backup directory: %w", err)
		}
		path = filepath.Join(dir, fmt.Sprintf("spotlight-%s.json", time.Now().Format("20060102-150405.000000000")))
	}
	data, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return "", fmt.Errorf("encode Spotlight record: %w", err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		return "", fmt.Errorf("write Spotlight record: %w", err)
	}
	return path, nil
}

// volumeUUID returns the UUID of the volume mounted at mount. For / it reads
// the data volume, which holds the index: / itself is an APFS snapshot, and
// diskutil reports a new UUID for it after every macOS update.
func (p *SystemSetupPlugin) volumeUUID(ctx context.Context, mount string) (string, error) {
	if mount == "/" {
		mount = dataVolumePrefix
	}
	raw, err := p.dockOutput(ctx, "diskutil", "info", "-plist", mount)
	if err != nil {
		return "", fmt.Errorf("diskutil info %s: %w", mount, err)
	}
	var info struct {
		VolumeUUID string `plist:"VolumeUUID"`
	}
	if _, err := plist.Unmarshal(raw, &info); err != nil {
		return "", fmt.Errorf("parse diskutil info %s: %w", mount, err)
	}
	if info.VolumeUUID == "" {
		return "", fmt.Errorf("diskutil info %s reports no volume UUID", mount)
	}
	return info.VolumeUUID, nil
}

// restoreSpotlight undoes one recorded apply: it switches each volume back to
// its previous indexing state (when its UUID still matches) and removes the
// directories DevEx excluded.
func (p *SystemSetupPlugin) restoreSpotlight(ctx context.Context, path string, dryRun bool) ([]sdk.Result, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read Spotlight record: %w", err)
	}
	var record spotlightRecord
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&record); err != nil || record.Version != 1 {
		return nil, fmt.Errorf("%s is not a DevEx Spotlight record", path)
	}
	volumes := make([]string, 0, len(record.Indexing))
	for volume := range record.Indexing {
		volumes = append(volumes, volume)
	}
	slices.Sort(volumes)
	for _, volume := range volumes {
		previous := record.Indexing[volume]
		if !filepath.IsAbs(volume) || filepath.Clean(volume) != volume || strings.ContainsAny(volume, "\x00\r\n") || previous == nil {
			return nil, fmt.Errorf("%s is not a DevEx Spotlight record: bad volume %q", path, volume)
		}
	}
	for _, dir := range record.Excluded {
		if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir || strings.ContainsAny(dir, "\x00\r\n") {
			return nil, fmt.Errorf("%s is not a DevEx Spotlight record: bad path %q", path, dir)
		}
	}

	var ops []string
	var skipped []sdk.Result
	for _, volume := range volumes {
		previous := onOff(*record.Indexing[volume])
		if reason := p.volumeChanged(ctx, volume, record.VolumeUUIDs[volume]); reason != "" {
			fmt.Printf("⚠ Skipping %s (indexing was %s): %s\n", volume, previous, reason)
			skipped = append(skipped, sdk.Result{Item: volume, Status: sdk.StatusSkipped, Error: reason})
			continue
		}
		fmt.Printf("Indexing %s: back to %s\n", volume, previous)
		ops = append(ops, "index", volume, previous, record.VolumeUUIDs[volume])
	}
	for _, dir := range record.Excluded {
		fmt.Printf("Remove from Spotlight Privacy: %s\n", dir)
		ops = append(ops, "include", dir)
	}
	note := ""
	if len(skipped) > 0 {
		note = fmt.Sprintf(" (volumes skipped: %d)", len(skipped))
	}
	result := sdk.Result{Item: "spotlight", Status: sdk.StatusSkipped}
	pending := p.spotlightRestartPending()
	if pending {
		fmt.Println("⚠ Spotlight did not restart after an earlier change to its Privacy list, so it may still use the old list")
	}
	if len(ops) == 0 {
		fmt.Printf("Nothing to restore from %s%s\n", path, note)
	}
	switch {
	case len(ops) == 0 && !pending:
	case len(ops) == 0 && dryRun:
		fmt.Println("Dry run: would restart Spotlight")
		result.Status = sdk.StatusPlanned
	case len(ops) == 0:
		if _, err := p.runSpotlightOps(ctx, nil); err != nil {
			return nil, err
		}
		fmt.Println("✓ Spotlight restarted and now uses its current Privacy list")
		result.Status = sdk.StatusInstalled
		result.Changes = []sdk.Change{spotlightRestartChange}
	case dryRun:
		fmt.Printf("Dry run: would restore Spotlight from %s%s\n", path, note)
		result.Status = sdk.StatusPlanned
	default:
		if _, err := p.runSpotlightOps(ctx, ops); err != nil {
			return nil, err
		}
		fmt.Printf("✓ Spotlight restored from %s%s\n", path, note)
		result.Status = sdk.StatusInstalled
		result.Changes = []sdk.Change{{Kind: "spotlight", Action: "restore", Name: path}}
	}
	return append(skipped, result), nil
}

// volumeChanged explains why the volume now mounted at mount can't be taken
// for the recorded one, or returns "" when its UUID matches.
func (p *SystemSetupPlugin) volumeChanged(ctx context.Context, mount, recorded string) string {
	if recorded == "" {
		return "the record has no volume UUID"
	}
	current, err := p.volumeUUID(ctx, mount)
	if err != nil {
		return fmt.Sprintf("its volume UUID can't be read; is it mounted? (%v)", err)
	}
	if current != recorded {
		return fmt.Sprintf("another volume is mounted there (UUID %s, recorded %s)", current, recorded)
	}
	return ""
}

func onOff(enabled bool) string {
	if enabled {
		return "on"
	}
	return "off"
}

// combinedOutput runs a read-only command in the user's session and returns
// stdout and stderr together: mdutil -s reports some errors on either.
func (p *SystemSetupPlugin) combinedOutput(ctx context.Context, name string, args ...string) ([]byte, error) {
	if p.commandOutput != nil {
		return p.commandOutput(ctx, name, args...)
	}
	var out bytes.Buffer
	err := sdk.RunOperation(ctx, sdk.ExecutionRequest{Privilege: sdk.OperationPrivilege{Scope: sdk.ScopeUser}, Name: name, Args: args}, sdk.OperationIO{Stdout: &out, Stderr: &out})
	return out.Bytes(), err
}

func (p *SystemSetupPlugin) mountOf(path string) (string, error) {
	if p.mountPoint != nil {
		return p.mountPoint(path)
	}
	return mountPoint(path)
}
