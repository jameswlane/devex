package main

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

	sdk "github.com/jameswlane/devex/packages/plugin-sdk"
)

func hasStudio(items []WingetItem) bool {
	return slices.ContainsFunc(items, func(item WingetItem) bool { return item.VisualStudio != nil })
}

// The preview and executor use the same argument vectors. Only the validated
// IDs enter winget's single override argument. setup.exe takes separate words.
type studioCommand struct {
	name string
	args []string
}

type studioPlan struct {
	studioCommand
	state     studioState
	restart   bool
	removal   bool
	license   string
	sdkNotice string
}

// Check SDK availability before changing even the first item of a batch.
func planStudioChanges(ctx context.Context, items []WingetItem, command string, offline bool) (map[int]studioPlan, WingetItem, error) {
	plans := make(map[int]studioPlan)
	for index, item := range items {
		if item.VisualStudio != nil {
			plan, err := item.planStudio(ctx, command, offline)
			if err != nil {
				return nil, item, err
			}
			plans[index] = plan
		}
	}
	return plans, WingetItem{}, nil
}

// An earlier item can change the product this one was planned for. The SDK list
// was read already, so look at the computer again without the network.
func (i WingetItem) replanStudio(ctx context.Context, command string, plan studioPlan) (studioPlan, error) {
	fresh, err := i.planStudio(ctx, command, true)
	if fresh.sdkNotice != "" {
		fresh.sdkNotice = plan.sdkNotice
	}
	return fresh, err
}

func (i WingetItem) planStudio(ctx context.Context, command string, offline bool) (studioPlan, error) {
	req := request{scope: "machine"}
	plan := studioPlan{studioCommand: studioCommand{"winget", req.changeArgs(command, i.effectivePackages()[0], "")}}
	if command == sdk.CommandUpgrade {
		return plan, nil
	}
	state, err := i.inspectStudio(ctx)
	if err != nil {
		return studioPlan{}, err
	}
	if command == sdk.CommandUninstall {
		return state.removalPlan(i.itemID())
	}
	if state.baseInstalled() {
		return studioPlan{restart: state.current.Restart, state: state}, nil
	}
	plan.state = state
	if len(state.missing) == 0 {
		return studioPlan{}, fmt.Errorf("incomplete Visual Studio installation at %s. Finish or repair it in Visual Studio Installer", state.current.Path)
	}
	prod := products[i.effectivePackages()[0]]
	if slices.Contains(state.missing, i.VisualStudio.sdkID()) {
		plan.sdkNotice, err = i.VisualStudio.sdkNote(ctx, prod.year, offline)
		if err != nil {
			return studioPlan{}, err
		}
	}
	additions := make([]string, 0, 2*len(state.missing))
	for _, id := range state.missing {
		additions = append(additions, "--add", id)
	}
	if in := state.current; in != nil {
		plan.name = state.installer
		plan.args = in.modifyArgs("")
		plan.args = append(plan.args, additions...)
	} else {
		plan.license = prod.license
		override := append([]string{"--quiet", "--wait", "--norestart"}, additions...)
		plan.args = append(plan.args, "--override", strings.Join(override, " "))
	}
	return plan, nil
}

// winget can launch an interactive uninstaller even with --silent. Select
// one product instance explicitly, including incomplete installations.
func (s studioState) removalPlan(name string) (studioPlan, error) {
	if len(s.instances) > 1 {
		paths := make([]string, 0, len(s.instances))
		for _, in := range s.instances {
			paths = append(paths, in.Path)
		}
		return studioPlan{}, fmt.Errorf("cannot choose which %s instance to uninstall: %s", name, strings.Join(paths, ", "))
	}
	if s.current == nil {
		return studioPlan{removal: true}, nil
	}
	return studioPlan{removal: true, studioCommand: studioCommand{s.installer, []string{"uninstall", "--installPath", s.current.Path, "--quiet", "--norestart"}}}, nil
}

func (plan studioCommand) detail() string {
	words := append([]string{plan.name}, plan.args...)
	for i, word := range words {
		if strings.ContainsAny(word, " \t") {
			words[i] = `"` + word + `"`
		}
	}
	return strings.Join(words, " ")
}

func (plan studioPlan) commands() []studioCommand {
	var commands []studioCommand
	if plan.name != "" {
		commands = append(commands, plan.studioCommand)
	}
	if len(plan.state.extensions) > 0 {
		commands = append(commands, plan.state.extensionCommand("<temporary .vsconfig>"))
	}
	return commands
}

func (plan studioPlan) notes(item WingetItem) []string {
	notes := []string{"System scope requires Run as administrator. A restart may be needed."}
	if plan.removal {
		notes = append(notes, "Uninstall removes the whole Visual Studio product, including components and workloads DevEx did not add.")
	} else {
		notes = append(notes, plan.installNotes(item)...)
	}
	commands := plan.commands()
	for _, cmd := range commands {
		notes = append(notes, cmd.detail())
	}
	if len(commands) == 0 {
		switch {
		case plan.removal:
			notes = append(notes, "Not installed. Nothing to remove.")
		case plan.restart:
			notes = append(notes, "Already satisfied. Restart Windows to finish the changes.")
		default:
			notes = append(notes, "Already satisfied.")
		}
	}
	return notes
}

func (plan studioPlan) installNotes(item WingetItem) []string {
	var notes []string
	for _, ext := range item.VisualStudio.Extensions {
		notes = append(notes, "Extension: "+ext.Name)
	}
	if len(plan.state.extensions) > 0 {
		notes = append(notes, "Extensions install for all users of this computer. Visual Studio Installer refuses unsigned ones.")
	}
	for _, id := range item.VisualStudio.Workloads {
		notes = append(notes, "Workload: "+id)
	}
	for _, id := range item.VisualStudio.Components {
		notes = append(notes, "Component: "+id)
	}
	if version := item.VisualStudio.WindowsSDK; version != "" {
		notes = append(notes, "Windows SDK: "+version)
	}
	if plan.sdkNotice != "" {
		notes = append(notes, plan.sdkNotice)
	}
	if plan.license != "" {
		notes = append(notes, plan.license)
	}
	return notes
}

func (plan studioPlan) preview(item WingetItem) sdk.Result {
	result := sdk.Result{Item: item.itemID(), Status: sdk.StatusPlanned}
	notes := plan.notes(item)
	fmt.Println(strings.Join(notes, "\n"))
	commands := plan.commands()
	if len(commands) == 0 {
		result.Status = sdk.StatusAlreadyInstalled
		if plan.removal {
			result.Status = sdk.StatusNotInstalled
		}
		return result
	}
	result.Changes = []sdk.Change{{Kind: "package", Action: commands[0].args[0], Name: item.effectivePackages()[0], Detail: map[string]any{"scope": "system", "notes": notes}}}
	return result
}

func describeStudio(ctx context.Context, desc sdk.Description, req request, items []WingetItem) (sdk.Description, error) {
	for _, item := range items {
		if item.VisualStudio == nil {
			for _, id := range item.effectivePackages() {
				desc.Actions = append(desc.Actions, sdk.PlannedAction{Kind: sdk.ActionPackage, Target: id, Scope: req.privilege(), Detail: fmt.Sprintf("winget %s %s", nativeVerb[desc.Command], id) + backendDetail(nativeVerb[desc.Command], id, req.backend)})
			}
			continue
		}
		plan, err := item.planStudio(ctx, desc.Command, req.offline)
		if err != nil {
			return sdk.Description{}, err
		}
		desc.Notes = append(desc.Notes, plan.notes(item)...)
		for _, cmd := range plan.commands() {
			desc.Actions = append(desc.Actions, sdk.PlannedAction{Kind: sdk.ActionPackage, Target: item.effectivePackages()[0], Scope: sdk.ScopeSystem, Detail: cmd.detail()})
		}
	}
	desc.AlreadySatisfied = len(desc.Actions) == 0
	return desc, nil
}

func (p *WingetPlugin) runStudio(ctx context.Context, plan studioCommand, id string) (bool, error) {
	if plan.name == "winget" {
		if !p.IsAvailable() {
			return false, fmt.Errorf("%s", errMissingWinget)
		}
		err := p.run(ctx, sdk.ScopeSystem, plan.args...)
		if err == nil || wingetRestart(err) {
			return err != nil, nil
		}
		// Even an "already installed" result must pass the component check.
		if code, ok := hresult(err); ok && isAlreadyDone(sdk.CommandInstall, code) {
			return false, nil
		}
		return false, explainStudioWinget(id, err)
	}
	// Even a quiet setup.exe prints its debug log, with stack traces for
	// harmless retries. It saves the same log in %TEMP%.
	fmt.Printf("Running Visual Studio Installer for %s. This can take several minutes. Logs: %%TEMP%%\\dd_*.log\n", id)
	err := sdk.RunOperation(ctx, sdk.ExecutionRequest{Privilege: sdk.OperationPrivilege{Scope: sdk.ScopeSystem}, Name: plan.name, Args: plan.args}, sdk.OperationIO{Stdin: os.Stdin})
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	return setupResult(err)
}

func (p *WingetPlugin) changeStudio(ctx context.Context, item WingetItem, command string, plan studioPlan) (sdk.Result, error) {
	result := sdk.Result{Item: item.itemID(), Status: sdk.StatusAlreadyInstalled}
	if plan.sdkNotice != "" {
		fmt.Fprintln(os.Stderr, "Notice:", plan.sdkNotice)
	}
	if plan.license != "" {
		fmt.Fprintln(os.Stderr, "Notice:", plan.license)
	}
	if plan.name == "" && len(plan.state.extensions) == 0 {
		if plan.removal {
			result.Status = sdk.StatusNotInstalled
		}
		if plan.restart {
			studioRestart(&result)
		}
		return result, nil
	}
	state, restart, err := p.applyStudio(ctx, item, plan)
	if restart {
		studioRestart(&result)
	}
	if err != nil {
		return result, err
	}
	if command == sdk.CommandUninstall {
		if state.current != nil {
			return result, fmt.Errorf("%s is still installed at %s after setup.exe uninstall", result.Item, state.current.Path)
		}
		result.Status = sdk.StatusRemoved
		result.Changes = wingetChanges(item.effectivePackages(), "removed")
		return result, nil
	}
	result.Status = sdk.StatusInstalled
	result.Changes = wingetChanges(item.effectivePackages(), "installed")
	return result, nil
}

func (p *WingetPlugin) applyStudio(ctx context.Context, item WingetItem, plan studioPlan) (studioState, bool, error) {
	state, restart := plan.state, plan.restart
	if plan.name != "" {
		var err error
		restart, err = p.runStudio(ctx, plan.studioCommand, item.effectivePackages()[0])
		if err != nil {
			return state, false, err
		}
		state, err = item.inspectStudio(ctx)
		restart = restart || (state.current != nil && state.current.Restart)
		if err != nil || plan.removal {
			return state, restart, err
		}
	}
	if err := item.verifyBase(state); err != nil {
		return state, restart, err
	}
	if len(state.extensions) > 0 {
		return p.installExtensions(ctx, item, state, restart)
	}
	return state, restart, nil
}

func (i WingetItem) verifyBase(state studioState) error {
	if len(state.missing) > 0 {
		missing := strings.Join(state.missing, ", ")
		if slices.Contains(state.missing, i.VisualStudio.sdkID()) {
			missing += " (Windows SDK " + i.VisualStudio.WindowsSDK + ")"
		}
		return fmt.Errorf("%s is still missing Visual Studio IDs: %s", i.itemID(), missing)
	}
	if !state.baseInstalled() {
		return fmt.Errorf("incomplete Visual Studio installation for %s", i.itemID())
	}
	return nil
}
