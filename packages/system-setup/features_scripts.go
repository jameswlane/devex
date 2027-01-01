package main

// firewallRuleScript defines Test-Rule, which tells a rule that isn't there from
// one that can't be read.
const firewallRuleScript = `
function Test-Rule($name) {
	try { return [bool](Get-NetFirewallRule -Name $name -ErrorAction Stop) } catch {
		if ($_.FullyQualifiedErrorId -like 'CmdletizationQuery_NotFound*') { return $false }
		throw
	}
}
`

// featuresInspectScript reports the state of the requested items and changes
// nothing. Windows refuses its DISM commands without administrator rights, also
// for reading. Win32_OptionalFeature still shows optional features then, but
// nothing documented shows capabilities.
const featuresInspectScript = firewallRuleScript + `
Send @{ kind = 'windows'; restart = [bool](Test-Path -LiteralPath 'HKLM:\SOFTWARE\Microsoft\Windows\CurrentVersion\Component Based Servicing\RebootPending') }
if ($request.features) {
	if ($request.elevated) {
		foreach ($item in @(Get-WindowsOptionalFeature -Online)) {
			Send @{ kind = 'feature'; name = $item.FeatureName; state = [string]$item.State }
		}
	} else {
		$states = @{ 1 = 'Enabled'; 2 = 'Disabled'; 3 = 'DisabledWithPayloadRemoved' }
		foreach ($item in @(Get-CimInstance -ClassName Win32_OptionalFeature)) {
			$state = $states[[int]$item.InstallState]
			if (-not $state) { $state = 'Unknown' }
			Send @{ kind = 'feature'; name = $item.Name; state = $state }
		}
	}
}
if ($request.capabilities -and $request.elevated) {
	foreach ($item in @(Get-WindowsCapability -Online)) {
		Send @{ kind = 'capability'; name = $item.Name; state = [string]$item.State }
	}
}
if ($request.services) {
	foreach ($item in @(Get-CimInstance -ClassName Win32_Service)) {
		if ($request.services -contains $item.Name) {
			Send @{ kind = 'service'; name = $item.Name; start = [string]$item.StartMode; running = ($item.State -eq 'Running') }
		}
	}
}
foreach ($rule in @($request.rules)) {
	if (Test-Rule $rule) { Send @{ kind = 'firewall'; name = $rule; state = 'Present' } }
	else { Send @{ kind = 'firewall'; name = $rule; state = 'Absent' } }
}
`

// featuresApplyScript brings every requested item to its wanted state and
// reports the state before and after. It never restarts Windows.
//
// One item can change another: Windows refuses to turn on a feature before the
// feature it belongs to, turns off everything that belongs to one, and removes
// the services of a capability. So the script goes through the items until a
// round changes nothing, and then compares Windows with how it was at the start.
// What changed without being requested is reported with side = true. The firewall
// rule is always reported, because reinstalling OpenSSH Server adds it again.
const featuresApplyScript = firewallRuleScript + `
$items = @($request.items)
$kinds = @($items | ForEach-Object { $_.kind })
function Read-Service($service) { return @{ start = [string]$service.StartMode; running = ($service.State -eq 'Running') } }
$own = @{} # services that are part of Windows
function Read-Kind($kind, $all) {
	if ($kind -eq 'feature') {
		foreach ($found in @(Get-WindowsOptionalFeature -Online)) { $all['feature/' + $found.FeatureName] = @{ state = [string]$found.State } }
	} elseif ($kind -eq 'capability') {
		foreach ($found in @(Get-WindowsCapability -Online)) { $all['capability/' + $found.Name] = @{ state = [string]$found.State } }
	} elseif ($kind -eq 'service') {
		foreach ($found in @(Get-CimInstance -ClassName Win32_Service)) {
			if (-not $found) { continue }
			$all['service/' + $found.Name] = Read-Service $found
			if ("$($found.PathName)".TrimStart('"').StartsWith($env:SystemRoot + '\', 'OrdinalIgnoreCase')) { $own['service/' + $found.Name] = $true }
		}
	} else {
		foreach ($rule in @($request.rules)) {
			if (Test-Rule $rule) { $all['firewall/' + $rule] = @{ state = 'Present' } } else { $all['firewall/' + $rule] = @{ state = 'Absent' } }
		}
	}
}
$reads = @(@('feature', 'capability') | Where-Object { $kinds -contains $_ }) + @('service', 'firewall')
function Read-Item($item) {
	if ($item.kind -eq 'feature') { return @{ state = [string](Get-WindowsOptionalFeature -Online -FeatureName $item.name).State } }
	if ($item.kind -eq 'capability') { return @{ state = [string](Get-WindowsCapability -Online -Name $item.name).State } }
	if ($item.kind -eq 'firewall') { if (Test-Rule $item.name) { return @{ state = 'Present' } } else { return @{ state = 'Absent' } } }
	$service = Get-CimInstance -ClassName Win32_Service | Where-Object { $_.Name -eq $item.name }
	if ($service) { return Read-Service $service }
}
function Test-Same($item, $now) {
	if ($item.kind -eq 'service') { return ($now.start -eq $item.start) -and ($now.running -eq [bool]$item.running) }
	return (@('Enabled', 'EnablePending', 'Installed', 'InstallPending', 'Present') -contains $now.state) -eq ($item.state -eq 'on')
}
function Switch-Item($item, $now) {
	if ($item.kind -eq 'service') {
		if ($now.start -ne $item.start) {
			$types = @{ Auto = 'Automatic'; Manual = 'Manual'; Disabled = 'Disabled' }
			Set-Service -Name $item.name -StartupType $types[$item.start]
		}
		if ($item.running -and -not $now.running) { Start-Service -Name $item.name }
		if ($now.running -and -not $item.running) { Stop-Service -Name $item.name }
		return $false
	}
	if ($item.kind -eq 'firewall') {
		if ($item.state -eq 'on') { throw 'DevEx does not add firewall rules' }
		Remove-NetFirewallRule -Name $item.name -ErrorAction Stop
		return $false
	}
	if ($item.kind -eq 'capability') {
		if ($item.state -eq 'on') { $done = Add-WindowsCapability -Online -Name $item.name }
		else { $done = Remove-WindowsCapability -Online -Name $item.name }
	} else {
		if ($item.state -eq 'on') { $done = Enable-WindowsOptionalFeature -Online -FeatureName $item.name -NoRestart }
		else { $done = Disable-WindowsOptionalFeature -Online -FeatureName $item.name -NoRestart }
	}
	return [bool](@($done) | Where-Object { $_.RestartNeeded })
}
$before = @{}
foreach ($kind in $reads) { Read-Kind $kind $before }
$problems = @{}
$restart = @{}
$switched = @{}
do {
	$progress = $false
	foreach ($item in $items) {
		$key = $item.kind + '/' + $item.name
		try {
			$now = Read-Item $item
			if (-not $now -or (Test-Same $item $now)) { $problems.Remove($key); continue }
			if ($restart[$key] -or $switched[$key] -ge 2) { continue }
			if (Switch-Item $item $now) { $restart[$key] = $true }
			$switched[$key] += 1
			$progress = $true
			$problems.Remove($key)
		} catch { $problems[$key] = $_.Exception.Message }
	}
} while ($progress)
$after = @{}
$unread = @{}
foreach ($kind in $reads) { try { Read-Kind $kind $after } catch { $unread[$kind] = $_.Exception.Message } }
$named = @{}
foreach ($item in $items) {
	$key = $item.kind + '/' + $item.name
	$named[$key] = $true
	$report = @{ kind = $item.kind; name = $item.name; restart = [bool]$restart[$key]; error = $problems[$key]; before = $before[$key]; after = $after[$key]; unread = $unread[$item.kind] }
	$report.missing = -not $report.unread -and -not $after.ContainsKey($key)
	Send $report
}
$off = [bool]($items | Where-Object { $_.state -eq 'off' })
# Windows removes a running OpenSSH Server at the next restart, and sshd with it.
$sshLeaves = [bool]($items | Where-Object { $_.kind -eq 'capability' -and $_.name -like 'OpenSSH.Server~*' -and $_.state -eq 'off' -and $restart['capability/' + $_.name] })
$needed = @{} # services that Windows starts for a listed one
function Add-Needed($name) {
	foreach ($service in @((Get-Service -Name $name).ServicesDependedOn)) {
		if ($service -and -not $needed['service/' + $service.Name]) { $needed['service/' + $service.Name] = $true; Add-Needed $service.Name }
	}
}
foreach ($item in $items) {
	if ($item.kind -eq 'service' -and $switched[$item.kind + '/' + $item.name]) { try { Add-Needed $item.name } catch { } }
}
foreach ($key in @($before.Keys)) {
	$kind, $name = $key -split '/', 2
	if ($named[$key] -or $unread[$kind]) { continue }
	if ($kind -eq 'service') {
		# The services of a signed-in user end in a number and come and go by themselves.
		if (-not $after.ContainsKey($key)) {
			if ($off -and $own[$key] -and $name -notmatch '_[0-9a-f]+$') { Send @{ kind = $kind; name = $name; side = $true; missing = $true; before = $before[$key] } }
		} elseif ($sshLeaves -and $name -eq 'sshd') {
			Send @{ kind = $kind; name = $name; side = $true; leaves = $true; before = $before[$key]; after = $after[$key] }
		} elseif ($needed[$key] -and $before[$key].running -ne $after[$key].running) {
			Send @{ kind = $kind; name = $name; side = $true; before = $before[$key]; after = $after[$key] }
		}
	} elseif ($after.ContainsKey($key) -and ($kind -eq 'firewall' -or $before[$key].state -ne $after[$key].state)) {
		Send @{ kind = $kind; name = $name; side = $true; before = $before[$key]; after = $after[$key] }
	}
}
`
