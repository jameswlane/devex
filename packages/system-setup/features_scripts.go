package main

// featuresInspectScript reports the state of the requested items and changes
// nothing. Windows refuses its DISM commands without administrator rights, also
// for reading. Win32_OptionalFeature still shows optional features then, but
// nothing documented shows capabilities.
const featuresInspectScript = `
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
`

// featuresApplyScript runs the requested operations in order and reports the
// state before and after each one. It never restarts Windows.
//
// A feature that fails is tried again once another one succeeded, because
// Windows refuses to turn on a feature before the feature it belongs to. Turning
// a feature on or off can also switch features that belong to it; those are
// reported with side = true.
const featuresApplyScript = `
function Read-Item($item) {
	if ($item.kind -eq 'feature') {
		return @{ state = [string](Get-WindowsOptionalFeature -Online -FeatureName $item.name).State }
	}
	if ($item.kind -eq 'capability') {
		return @{ state = [string](Get-WindowsCapability -Online -Name $item.name).State }
	}
	$service = Get-CimInstance -ClassName Win32_Service | Where-Object { $_.Name -eq $item.name }
	if (-not $service) { return @{ missing = $true } }
	return @{ start = [string]$service.StartMode; running = ($service.State -eq 'Running') }
}
function Test-Same($item, $now) {
	if ($item.kind -eq 'service') {
		return ($now.start -eq $item.start) -and ($now.running -eq [bool]$item.running)
	}
	return (@('Enabled', 'EnablePending', 'Installed', 'InstallPending') -contains $now.state) -eq ($item.state -eq 'on')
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
	if ($item.kind -eq 'capability') {
		if ($item.state -eq 'on') { $done = Add-WindowsCapability -Online -Name $item.name }
		else { $done = Remove-WindowsCapability -Online -Name $item.name }
	} else {
		if ($item.state -eq 'on') { $done = Enable-WindowsOptionalFeature -Online -FeatureName $item.name -NoRestart }
		else { $done = Disable-WindowsOptionalFeature -Online -FeatureName $item.name -NoRestart }
	}
	return [bool]$done.RestartNeeded
}
function Invoke-Item($item) {
	$report = @{ kind = $item.kind; name = $item.name; restart = $false }
	try {
		$now = Read-Item $item
		$report.before = $now
		$report.after = $now
		if ($now.missing) { $report.missing = $true; return $report }
		if (Test-Same $item $now) { return $report }
		$report.restart = Switch-Item $item $now
	} catch {
		$report.error = $_.Exception.Message
	}
	try { $report.after = Read-Item $item } catch { if (-not $report.error) { $report.error = $_.Exception.Message } }
	return $report
}
function Read-Features {
	$states = @{}
	foreach ($item in @(Get-WindowsOptionalFeature -Online)) { $states[$item.FeatureName] = [string]$item.State }
	return $states
}
$named = @($request.items | Where-Object { $_.kind -eq 'feature' } | ForEach-Object { $_.name })
$earlier = @{}
if ($named) { $earlier = Read-Features }
$waiting = @($request.items)
while ($waiting) {
	$failed = @()
	$progress = $false
	foreach ($item in $waiting) {
		$report = Invoke-Item $item
		if ($report.error -and $item.kind -eq 'feature') {
			$failed += @{ item = $item; report = $report }
			continue
		}
		$progress = $progress -or ($item.kind -eq 'feature')
		Send $report
	}
	$waiting = @()
	if ($progress) { $waiting = @($failed | ForEach-Object { $_.item }) }
	else { foreach ($entry in $failed) { Send $entry.report } }
}
if ($named) {
	$later = Read-Features
	foreach ($name in $later.Keys) {
		if (($named -notcontains $name) -and $earlier.ContainsKey($name) -and $earlier[$name] -ne $later[$name]) {
			Send @{ kind = 'feature'; name = $name; side = $true; restart = $false; before = @{ state = $earlier[$name] }; after = @{ state = $later[$name] } }
		}
	}
}
`
