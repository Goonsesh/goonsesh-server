# Installs Goonsesh Server on Windows from PowerShell:
#
#   irm https://goonsesh.com/server/install.ps1 | iex
#
# Why a command and not only the Setup.exe: the installer is not signed with a code-signing
# certificate, and a file a BROWSER downloads is marked "from the internet" - Windows then shows
# "Windows protected your PC" and the member has to click "More info" and "Run anyway". A file
# PowerShell downloads carries no such mark. Running the command again installs the newest version
# over the old one; the library (%APPDATA%\Goonsesh Server) is not touched.
#
# What it does, and nothing else: reads the current version's address and checksum from goonsesh.com,
# downloads the installer, checks it and runs it. The installer puts the app into
# %LOCALAPPDATA%\Programs for this user (no administrator prompt) and starts it.
#
# For testing: $env:GOONSESH_MANIFEST (another manifest URL).
$ErrorActionPreference = 'Stop'
# Windows PowerShell 5.1: TLS 1.2 is not on by default on older Windows 10, and its progress bar
# makes a download many times slower.
[Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
$ProgressPreference = 'SilentlyContinue'

# (No "exit": piped into iex that would close the member's PowerShell window.)
function Stop-Install($why) { throw "Goonsesh Server was not installed: $why" }

function Install-GoonseshServer {
    if (-not [Environment]::Is64BitOperatingSystem) { Stop-Install 'it needs a 64-bit Windows.' }
    # Not from a PowerShell "as administrator": the installer starts the app from here, and a server
    # that answers the network (and ffmpeg reading every video) must not run with administrator rights.
    $me = New-Object Security.Principal.WindowsPrincipal([Security.Principal.WindowsIdentity]::GetCurrent())
    if ($me.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
        Stop-Install 'this PowerShell runs as administrator. Open a normal PowerShell window and run the command there.'
    }

    $manifestUrl = if ($env:GOONSESH_MANIFEST) { $env:GOONSESH_MANIFEST } else { 'https://goonsesh.com/goonsesh-server.json' }
    try { $manifest = Invoke-RestMethod -Uri $manifestUrl -UseBasicParsing } catch { Stop-Install 'goonsesh.com did not answer.' }
    $url = $manifest.downloads.windows
    $sum = $manifest.sha256.windows
    if (-not $url) { Stop-Install 'there is no download for Windows yet.' }
    if (-not $sum) { Stop-Install 'the download has no checksum.' }

    $setup = Join-Path ([IO.Path]::GetTempPath()) ("Goonsesh-Server-Setup-" + [Guid]::NewGuid().ToString('N') + ".exe")
    try {
        Write-Host "Downloading Goonsesh Server $($manifest.version)..."
        try { Invoke-WebRequest -Uri $url -OutFile $setup -UseBasicParsing } catch { Stop-Install 'the download failed.' }
        if ((Get-FileHash -Path $setup -Algorithm SHA256).Hash -ne $sum.ToUpper()) { Stop-Install 'the download is damaged (checksum differs).' }
        # Nothing here was marked by a browser; this only matters if a policy marks every download.
        Unblock-File -Path $setup -ErrorAction SilentlyContinue

        Write-Host 'Installing...'
        # /S: no installer window. It stops a running Goonsesh Server, installs and starts the new one.
        # WaitForExit and not -Wait: -Wait also waits for what the installer starts, and that is the
        # app, which keeps running.
        $run = Start-Process -FilePath $setup -ArgumentList '/S' -PassThru
        $run.WaitForExit()
        if ($run.ExitCode -ne 0) { Stop-Install "the installer ended with code $($run.ExitCode)." }
        Write-Host "Goonsesh Server $($manifest.version) is installed and starting - look for its icon next to the clock." -ForegroundColor Green
        Write-Host 'To remove it: Settings > Apps > Installed apps > Goonsesh Server.'
    }
    finally {
        Remove-Item -Path $setup -Force -ErrorAction SilentlyContinue
    }
}

try { Install-GoonseshServer } catch { Write-Host $_.Exception.Message -ForegroundColor Red }
