# Windows Features and WSL for DevEx

Turn on Windows optional features, or install Windows Subsystem for Linux (WSL)
without a Linux distribution. DevEx uses this plugin only for applications whose
entry names `provider: windows-feature`. Setup never picks it as a default.

## Operations

| Command | What it does |
| --- | --- |
| `install` | Turn on the listed features that are off, or install WSL. Leave everything that is on or installed alone. |
| `is-installed` | Installed when all listed features are on, or when WSL is there. |
| `uninstall` | Turn off the features DevEx turned on. WSL stays. |
| `describe` | List each change, without making it. |

## Application examples

```yaml
name: Virtual machine platform
description: Windows features that virtual machines need
category: System Utilities
role: system-packages
install:
  - provider: windows-feature
    platforms: [windows]
    windows-feature:
      features: [VirtualMachinePlatform, HypervisorPlatform]
```

```yaml
name: WSL
description: Windows Subsystem for Linux, without a Linux distribution
category: System Utilities
role: system-packages
install:
  - provider: windows-feature
    platforms: [windows]
    windows-feature:
      wsl: true
```

## Fields

Set exactly one of these inside the `windows-feature:` section.

| Field | What it sets |
| --- | --- |
| `features` | Names of up to 16 Windows optional features. To list them, run `Get-WindowsOptionalFeature -Online` in an administrator PowerShell. No wildcards. DevEx changes nothing when your edition of Windows lacks one of them. |
| `wsl` | `true` runs Microsoft's `wsl.exe --install --no-distribution`. This also turns on `VirtualMachinePlatform`, and on Windows 10 `Microsoft-Windows-Subsystem-Linux`. |

## Administrator rights

Changes need an administrator, because they change Windows for every user.

- In a regular terminal, Windows asks once per application. The program it asks
  about is Windows PowerShell for features, and Microsoft's `wsl.exe` for WSL.
  If you decline, nothing changes.
- In a terminal opened with **Run as administrator**, there is no prompt.
- An unattended run without these rights stops before it changes anything.

`is-installed` and `describe` need no rights.

With `--offline`, DevEx doesn't install WSL, and Windows turns on features only
from files it already has.

## Restart

DevEx never restarts Windows. When a restart is needed, it says so and sets
`{"restart_required":true}` in the result data.

Without administrator rights, Windows shows a feature that waits for a restart
like a finished one. DevEx then reports `restart_required` whenever Windows
waits for a restart, also when an update is the reason.

## Undo

- DevEx records each feature it turned on. `uninstall` turns off only those. A
  feature that was on before stays on, and DevEx says so. So does a feature
  from a run that failed halfway, because DevEx can't tell who turned it on.
- Other software can use the same feature: WSL 2 needs `VirtualMachinePlatform`,
  for example. DevEx doesn't check this before it turns a feature off.
- DevEx never removes WSL, because every account on the PC uses the same one,
  and the files in a Linux distribution can go away with it. To remove it
  yourself, run `wsl --uninstall`. An older Windows 10 with the built-in WSL
  doesn't have that command: turn off **Windows Subsystem for Linux** in **Turn
  Windows features on or off** there. Windows can need a restart.
