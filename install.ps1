# Install the KubeZilla CLI (kz) on Windows from GitHub releases.
#
#   PowerShell:  irm https://raw.githubusercontent.com/ajeetraina/kubezilla/main/install.ps1 | iex
#   CMD:         powershell -ExecutionPolicy Bypass -c "irm https://raw.githubusercontent.com/ajeetraina/kubezilla/main/install.ps1 | iex"
#
# Environment:
#   KZ_VERSION    release tag to install, e.g. v0.3.1 (default: latest)
#   INSTALL_DIR   where to put kz.exe (default: %LOCALAPPDATA%\kubezilla\bin)
#
# If cosign is on your PATH, the installer also verifies the keyless Sigstore
# signature on checksums.txt before trusting it. See docs/verify.md.

$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'   # Invoke-WebRequest is much faster without the progress bar
$repo = 'ajeetraina/kubezilla'

# Windows PowerShell 5.1 may default to TLS 1.0; GitHub requires TLS 1.2.
[Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12

function Say($msg) { Write-Host "kz: $msg" }

# Architecture: amd64 or arm64.
$arch = switch ([System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString()) {
    'X64'   { 'amd64' }
    'Arm64' { 'arm64' }
    default { throw "kz install: unsupported architecture $_ - download kz manually from https://github.com/$repo/releases/latest" }
}

# Version: KZ_VERSION or the latest release (resolved via the release redirect, no API rate limit).
$version = $env:KZ_VERSION
if (-not $version) {
    $req = [System.Net.HttpWebRequest]::Create("https://github.com/$repo/releases/latest")
    $req.AllowAutoRedirect = $false
    $resp = $req.GetResponse()
    $version = ($resp.Headers['Location'] -split '/tag/')[-1]
    $resp.Close()
    if (-not $version) { throw 'kz install: could not determine the latest release' }
}
if (-not $version.StartsWith('v')) { $version = "v$version" }

$archive = "kz_$($version.TrimStart('v'))_windows_$arch.zip"
$base = "https://github.com/$repo/releases/download/$version"
$tmp = Join-Path ([System.IO.Path]::GetTempPath()) ("kz-" + [System.Guid]::NewGuid())
New-Item -ItemType Directory -Path $tmp | Out-Null

try {
    Say "downloading kz $version (windows/$arch)"
    Invoke-WebRequest -UseBasicParsing -Uri "$base/$archive" -OutFile (Join-Path $tmp $archive)
    Invoke-WebRequest -UseBasicParsing -Uri "$base/checksums.txt" -OutFile (Join-Path $tmp 'checksums.txt')

    if (Get-Command cosign -ErrorAction SilentlyContinue) {
        $bundle = Join-Path $tmp 'checksums.txt.sigstore.json'
        $haveBundle = $true
        try { Invoke-WebRequest -UseBasicParsing -Uri "$base/checksums.txt.sigstore.json" -OutFile $bundle }
        catch { $haveBundle = $false }
        if ($haveBundle) {
            $identity = "^https://github\.com/$repo/\.github/workflows/release\.yaml@refs/tags/v"
            # cosign reports on stderr; with 'Stop', PowerShell 5.1 would treat that as a terminating error.
            $prevEap = $ErrorActionPreference
            $ErrorActionPreference = 'Continue'
            $null = & cosign verify-blob --bundle $bundle --certificate-identity-regexp $identity --certificate-oidc-issuer 'https://token.actions.githubusercontent.com' (Join-Path $tmp 'checksums.txt') 2>&1
            $rc = $LASTEXITCODE
            $ErrorActionPreference = $prevEap
            if ($rc -ne 0) { throw "kz install: cosign could not verify the signature on checksums.txt for $version" }
            Say 'signature verified (cosign)'
        } else {
            Say "no signature published for $version; relying on the SHA-256 checksum"
        }
    }

    $line = Get-Content (Join-Path $tmp 'checksums.txt') | Where-Object { $_ -match "\s$([regex]::Escape($archive))$" }
    if (-not $line) { throw "kz install: no checksum for $archive in checksums.txt" }
    $expected = ($line -split '\s+')[0].ToLower()
    $actual = (Get-FileHash -Algorithm SHA256 (Join-Path $tmp $archive)).Hash.ToLower()
    if ($expected -ne $actual) { throw "kz install: checksum mismatch for $archive" }
    Say 'checksum verified'

    Expand-Archive -Path (Join-Path $tmp $archive) -DestinationPath $tmp -Force
    $dir = $env:INSTALL_DIR
    if (-not $dir) {
        $root = if ($env:LOCALAPPDATA) { $env:LOCALAPPDATA } else { Join-Path $HOME '.local' }
        $dir = Join-Path $root 'kubezilla\bin'
    }
    New-Item -ItemType Directory -Force -Path $dir | Out-Null
    Copy-Item -Force (Join-Path $tmp 'kz.exe') (Join-Path $dir 'kz.exe')
    Say "installed $(Join-Path $dir 'kz.exe')"

    # Add to the user PATH (no admin needed) and to this session.
    if ($IsWindows -or $env:OS -eq 'Windows_NT') {
        $userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
        if (-not (($userPath -split ';') -contains $dir)) {
            $newPath = (@($userPath, $dir) | Where-Object { $_ }) -join ';'
            [Environment]::SetEnvironmentVariable('Path', $newPath, 'User')
            Say "added $dir to your user PATH - open a new terminal to use kz everywhere"
        }
        if (-not (($env:Path -split ';') -contains $dir)) { $env:Path = "$env:Path;$dir" }
        & (Join-Path $dir 'kz.exe') version
    }
}
finally {
    Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue
}
