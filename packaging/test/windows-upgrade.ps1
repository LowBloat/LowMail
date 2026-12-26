# CI test of the Windows setup (never run it on a machine with a real install):
#   1. installs the Tauri setup silently, starts that app and adds an account
#      on the test mail server;
#   2. runs the new setup the way the Tauri updater does (/P /UPDATE /R /ARGS)
#      and checks that it closed the old app, replaced lowmail-desktop.exe with
#      the Go build, kept the registry values, the mailto: handler and the
#      shortcuts, and restarted the app;
#   3. checks that the updated app opens the inbox of that account (so the
#      database and the saved password survived) and a mailto: link;
#   4. uninstalls silently and checks that files, shortcuts and registry
#      entries are gone while the user's mail and settings stay;
#   5. does a fresh silent install, starts it and uninstalls it;
#   6. installs the Tauri MSI (all users) and checks that the setup replaces it.
param(
	[Parameter(Mandatory)] [string] $TauriSetup,
	[Parameter(Mandatory)] [string] $TauriMsi,
	[Parameter(Mandatory)] [string] $Setup,
	[Parameter(Mandatory)] [string] $BuiltExe,
	# cmd/lowmail-testserver
	[Parameter(Mandatory)] [string] $TestServer,
	[Parameter(Mandatory)] [string] $Version
)
$ErrorActionPreference = 'Stop'

$dir = Join-Path $env:LOCALAPPDATA 'LowMail'
$exe = Join-Path $dir 'lowmail-desktop.exe'
$uninstaller = Join-Path $dir 'uninstall.exe'
$database = Join-Path $env:APPDATA 'dev.lowbloat.lowmail\lowmail.db'
$uninstKey = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Uninstall\LowMail'
$dirKey = 'HKCU:\Software\LowBloat\LowMail'
$mailtoKey = 'HKCU:\Software\Classes\mailto'
$startMenuLnk = Join-Path ([Environment]::GetFolderPath('Programs')) 'LowMail.lnk'
$desktopLnk = Join-Path ([Environment]::GetFolderPath('Desktop')) 'LowMail.lnk'
$valueNames = 'DisplayName', 'DisplayIcon', 'DisplayVersion', 'Publisher', 'InstallLocation',
	'UninstallString', 'MainBinaryName', 'NoModify', 'NoRepair', 'EstimatedSize'

# DevTools ports for windows-app.mjs. The Tauri app gets its port through
# WebView2's own variable; the Go app, which the setups start too, inherits
# this one.
$tauriPort = 9222
$goPort = 9333
$env:LOWMAIL_WEBVIEW_ARGS = "--remote-debugging-port=$goPort"
$env:LOWMAIL_LINKS_FILE = Join-Path $env:TEMP 'lowmail-links.txt'

function Assert([bool] $condition, [string] $message) {
	if (-not $condition) { throw "FAILED: $message" }
	Write-Host "ok: $message"
}

function Invoke-Setup([string] $path, [string] $arguments) {
	Write-Host "> $path $arguments"
	$process = Start-Process -FilePath $path -ArgumentList $arguments -PassThru
	$null = $process.Handle # keeps the exit code readable
	# Only this process: the app it starts keeps running.
	if (-not $process.WaitForExit(300000)) { throw "$path did not finish" }
	Assert ($process.ExitCode -eq 0) "$([IO.Path]::GetFileName($path)) $arguments exits with 0 (got $($process.ExitCode))"
}

function Test-App([int] $port) {
	& bun (Join-Path $PSScriptRoot 'windows-app.mjs') $port @args
	if ($LASTEXITCODE -ne 0) { throw "FAILED: $args" }
}

function Get-AppProcess {
	@(Get-Process -Name lowmail-desktop -ErrorAction SilentlyContinue | Where-Object { $_.Path -eq $exe })
}

function Get-ShortcutTarget([string] $lnk) {
	(New-Object -ComObject WScript.Shell).CreateShortcut($lnk).TargetPath
}

function Get-Values {
	$key = Get-ItemProperty $uninstKey
	$values = @{}
	foreach ($name in $valueNames) { $values[$name] = $key.$name }
	$values
}

# The mailto: handler as one text, to compare and to show.
function Get-Mailto {
	$root = Get-ItemProperty $mailtoKey
	@(
		"(default)=$($root.'(default)')"
		"URL Protocol=$($root.'URL Protocol')"
		"DefaultIcon=$((Get-ItemProperty "$mailtoKey\DefaultIcon").'(default)')"
		"command=$((Get-ItemProperty "$mailtoKey\shell\open\command").'(default)')"
	) -join '; '
}

function Wait-Started([datetime] $since) {
	$deadline = (Get-Date).AddSeconds(20)
	while ((Get-Date) -lt $deadline) {
		if (@(Get-AppProcess | Where-Object { $_.StartTime -ge $since }).Count -gt 0) { return $true }
		Start-Sleep -Milliseconds 500
	}
	$false
}

function Wait-Uninstalled {
	Write-Host "> $uninstaller /S"
	# The NSIS uninstaller copies itself to %TEMP% and returns at once.
	Start-Process -FilePath $uninstaller -ArgumentList '/S'
	$deadline = (Get-Date).AddSeconds(120)
	while ((Test-Path $exe) -or (Test-Path $uninstKey) -or (Test-Path $uninstaller)) {
		if ((Get-Date) -gt $deadline) { throw 'the uninstaller did not finish' }
		Start-Sleep -Milliseconds 500
	}
	Start-Sleep -Seconds 2
	Assert (-not (Test-Path $dir)) 'install folder removed'
	Assert (-not (Test-Path $uninstKey)) 'uninstall entry removed'
	Assert (-not (Test-Path $dirKey)) 'HKCU\Software\LowBloat\LowMail removed'
	Assert (-not (Test-Path $mailtoKey)) 'mailto: handler removed'
	Assert (-not (Test-Path $startMenuLnk)) 'Start Menu shortcut removed'
	Assert (-not (Test-Path $desktopLnk)) 'desktop shortcut removed'
	Assert ((Get-AppProcess).Count -eq 0) 'no LowMail process left'
	Assert (Test-Path $database) 'accounts, settings and mail kept'
}

Write-Host '== Test mail server'
$imap, $smtp, $sieve, $dav = 21143, 21025, 24190, 25232
$server = Start-Process -FilePath $TestServer -PassThru -WindowStyle Hidden `
	-ArgumentList "--imap-port $imap --smtp-port $smtp --sieve-port $sieve --dav-port $dav"
try {
	Write-Host '== Tauri install'
	Invoke-Setup $TauriSetup '/S'
	Assert (Test-Path $exe) 'Tauri lowmail-desktop.exe installed'
	$tauriValues = Get-Values
	Write-Host ($tauriValues | Out-String)
	$tauriMailto = Get-Mailto
	Assert (Test-Path $startMenuLnk) 'Tauri Start Menu shortcut exists'
	$hadDesktopLnk = Test-Path $desktopLnk

	$env:WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS = "--remote-debugging-port=$tauriPort"
	Start-Process -FilePath $exe
	Remove-Item Env:WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS
	Test-App $tauriPort add-account $imap $smtp $sieve
	$oldProcesses = Get-AppProcess
	Assert ($oldProcesses.Count -gt 0) 'Tauri app running'
	Assert (Test-Path $database) "accounts are in $database"

	Write-Host '== Update with the new setup, as the Tauri updater runs it'
	$updateStart = Get-Date
	Invoke-Setup $Setup '/P /UPDATE /R /ARGS'
	foreach ($old in $oldProcesses) {
		Assert ($null -eq (Get-Process -Id $old.Id -ErrorAction SilentlyContinue)) "Tauri app (pid $($old.Id)) closed by the setup"
	}
	Assert ((Get-FileHash $exe).Hash -eq (Get-FileHash $BuiltExe).Hash) 'lowmail-desktop.exe is the Go build'
	Assert (Test-Path $uninstaller) 'uninstall.exe present'
	$files = @(Get-ChildItem $dir | ForEach-Object Name | Sort-Object) -join ', '
	Assert ($files -eq 'lowmail-desktop.exe, THIRD_PARTY_LICENSES.txt, THIRD_PARTY_NOTICES.md, uninstall.exe') "install folder holds the app, its notices and uninstall.exe only ($files)"
	$values = Get-Values
	Write-Host ($values | Out-String)
	Assert ($values.DisplayVersion -eq $Version) "DisplayVersion is $Version"
	Assert ($values.EstimatedSize -gt 0) 'EstimatedSize set'
	foreach ($name in $valueNames | Where-Object { $_ -notin 'DisplayVersion', 'EstimatedSize' }) {
		Assert ("$($values[$name])" -eq "$($tauriValues[$name])") "$name unchanged ($($values[$name]))"
	}
	Assert ((Get-Mailto) -eq $tauriMailto) "mailto: handler unchanged ($tauriMailto)"
	Assert ((Get-ItemProperty $dirKey).'(default)' -eq $dir) 'HKCU\Software\LowBloat\LowMail points at the install folder'
	Assert ((Get-ShortcutTarget $startMenuLnk) -eq $exe) 'Start Menu shortcut kept, opens lowmail-desktop.exe'
	Assert ((Test-Path $desktopLnk) -eq $hadDesktopLnk) 'desktop shortcut left as it was'

	Assert (Wait-Started $updateStart) '/R started the updated app'
	Test-App $goPort inbox
	# Links open in the browser, or for this test in a file.
	Test-App $goPort link $env:LOWMAIL_LINKS_FILE

	# What Windows runs for a link once the user picked LowMail for mailto:.
	$command = (Get-ItemProperty "$mailtoKey\shell\open\command").'(default)'
	Assert ($command -match '^"([^"]+)" "%1"$') "mailto: command is a program and its link ($command)"
	Start-Process -FilePath $Matches[1] -ArgumentList '"mailto:bob@lowmail.test?subject=Opened%20by%20Windows"'
	Test-App $goPort compose 'Opened by Windows'

	Write-Host '== Uninstall (closes the running app)'
	Wait-Uninstalled

	Write-Host '== Fresh silent install'
	Invoke-Setup $Setup '/S'
	Assert ((Get-FileHash $exe).Hash -eq (Get-FileHash $BuiltExe).Hash) 'lowmail-desktop.exe installed'
	$values = Get-Values
	Assert ($values.DisplayVersion -eq $Version) "DisplayVersion is $Version"
	Assert ($values.InstallLocation -eq "`"$dir`"") 'InstallLocation is the quoted install folder'
	Assert ($values.UninstallString -eq "`"$uninstaller`"") 'UninstallString is the quoted uninstaller'
	Assert ($values.MainBinaryName -eq 'lowmail-desktop.exe') 'MainBinaryName is lowmail-desktop.exe'
	Assert ((Get-Mailto) -eq $tauriMailto) 'mailto: handler registered as the Tauri setup did'
	Assert ((Get-ShortcutTarget $startMenuLnk) -eq $exe) 'Start Menu shortcut created'
	Assert ((Get-ShortcutTarget $desktopLnk) -eq $exe) 'desktop shortcut created'
	Assert ((Get-AppProcess).Count -eq 0) 'no restart without /R'
	Start-Process -FilePath $exe
	Test-App $goPort inbox
	Wait-Uninstalled

	Write-Host '== Tauri MSI install (all users), updated with the new setup'
	$msiExe = Join-Path $env:ProgramFiles 'LowMail\lowmail-desktop.exe'
	$msi = Start-Process -FilePath msiexec.exe -ArgumentList "/i `"$TauriMsi`" /qn /norestart" -Wait -PassThru
	Assert ($msi.ExitCode -eq 0) "msiexec exits with 0 (got $($msi.ExitCode))"
	Assert (Test-Path $msiExe) "$msiExe installed"
	$updateStart = Get-Date
	Invoke-Setup $Setup '/P /UPDATE /R /ARGS'
	Assert (-not (Test-Path $msiExe)) 'copy for all users removed'
	Assert ((Get-FileHash $exe).Hash -eq (Get-FileHash $BuiltExe).Hash) 'lowmail-desktop.exe installed for this user'
	Assert ((Get-Mailto) -eq $tauriMailto) 'mailto: handler registered for this user'
	Assert ((Get-ShortcutTarget $startMenuLnk) -eq $exe) 'Start Menu shortcut created'
	Assert (Wait-Started $updateStart) '/R started the updated app'
	Test-App $goPort inbox
	Wait-Uninstalled
} finally {
	Stop-Process -Id $server.Id -Force -ErrorAction SilentlyContinue
}
