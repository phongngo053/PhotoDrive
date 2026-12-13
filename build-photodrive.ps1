param([string]$Installer)

$ErrorActionPreference = 'Stop'
if ($Installer) { $Installer = (Resolve-Path -LiteralPath $Installer).Path }
Push-Location $PSScriptRoot
$originalCGO = $env:CGO_ENABLED
try {
    $msi = Join-Path $PSScriptRoot 'cmd\photodrive\winfsp.msi'
    $expected = (Get-Content -Raw -LiteralPath 'cmd\photodrive\winfsp.sha256').Trim()
    if (!$Installer) {
        $Installer = $msi
        if (!(Test-Path -LiteralPath $msi)) {
            Invoke-WebRequest -UseBasicParsing -Uri 'https://github.com/winfsp/winfsp/releases/download/v2.2/winfsp-2.2.26323.msi' -OutFile $msi
        }
    }
    if ((Get-FileHash -Algorithm SHA256 -LiteralPath $Installer).Hash -ne $expected) {
        throw "Unexpected WinFsp SHA-256. Check $Installer before rebuilding."
    }
    $signature = Get-AuthenticodeSignature -LiteralPath $Installer
    if ($signature.Status -ne 'Valid' -or $signature.SignerCertificate.Subject -notlike 'CN=NAVIMATICS LLC,*') {
        throw 'WinFsp publisher verification failed.'
    }
    if ($Installer -ne $msi) { Copy-Item -LiteralPath $Installer -Destination $msi }
    $env:CGO_ENABLED = '0'
    go generate ./cmd/photodrive
    if ($LASTEXITCODE) { throw 'Icon generation failed.' }
    go build -tags winfsp_bundle -trimpath -ldflags '-H=windowsgui -s -w' -o PhotoDrive.exe ./cmd/photodrive
    if ($LASTEXITCODE) { throw 'PhotoDrive build failed.' }
    $exe = Get-Item -LiteralPath 'PhotoDrive.exe'
    # A console EXE opens a terminal before Go can run any startup code.
    $reader = [IO.BinaryReader]::new($exe.OpenRead())
    try {
        $reader.BaseStream.Position = 0x3c
        $peOffset = $reader.ReadUInt32()
        # PE signature, COFF header, then Subsystem at optional header offset 68.
        $reader.BaseStream.Position = $peOffset + 4 + 20 + 68
        if ($reader.ReadUInt16() -ne 2) { throw 'PhotoDrive.exe must use the Windows GUI subsystem.' }
    } finally {
        $reader.Dispose()
    }
    $tag = 'v' + $exe.VersionInfo.ProductVersion
    if (!(Select-String -LiteralPath 'cmd/photodrive/update_windows.go' -Pattern ('appVersion\s*=\s*"' + [regex]::Escape($tag) + '"') -Quiet)) {
        throw 'Windows product version does not match appVersion.'
    }
    # Older shortcuts and Windows sign-in may still launch this filename.
    $desktop = Join-Path $PSScriptRoot 'PhotoDrive-Desktop.exe'
    if (Test-Path -LiteralPath $desktop -PathType Leaf) {
        Copy-Item -LiteralPath $exe.FullName -Destination $desktop
        if ((Get-FileHash -LiteralPath $desktop).Hash -ne (Get-FileHash -LiteralPath $exe.FullName).Hash) {
            throw 'PhotoDrive-Desktop.exe does not match PhotoDrive.exe.'
        }
    }
    $exe
} finally {
    $env:CGO_ENABLED = $originalCGO
    Pop-Location
}
