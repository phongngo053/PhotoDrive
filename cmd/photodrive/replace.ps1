$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName System.Windows.Forms
$current = $env:PD_CURRENT
$next = $env:PD_NEXT
$backup = $next + '.bak'
try {
    $owner = Get-Process -Id ([int]$env:PD_OWNER) -ErrorAction SilentlyContinue
    if ($owner -and !$owner.WaitForExit(30000)) { throw 'timeout' }
    $sha = [Security.Cryptography.SHA256]::Create()
    $file = [IO.File]::OpenRead($next)
    try {
        $digest = [BitConverter]::ToString($sha.ComputeHash($file)).Replace('-', '')
    } finally {
        $file.Dispose()
        $sha.Dispose()
    }
    if ([Diagnostics.FileVersionInfo]::GetVersionInfo($current).ProductVersion -ne $env:PD_VERSION -or
        [Diagnostics.FileVersionInfo]::GetVersionInfo($next).ProductVersion -ne $env:PD_NEW_VERSION -or
        $digest -ne $env:PD_SHA) {
        throw 'version or checksum mismatch'
    }
    [IO.File]::Replace($next, $current, $backup)
    try {
        if ($env:PD_DRIVE -notmatch '^[a-zA-Z]:$') { throw 'invalid mount' }
        $drive = $env:PD_DRIVE
        $launchArgs = @('-desktop','-mount',$drive)
        if ($env:PD_WRITE -ne 'true') { $launchArgs += '-writeback=false' }
        foreach ($key in @('PD_CURRENT','PD_NEXT','PD_OWNER','PD_SHA','PD_VERSION','PD_NEW_VERSION','PD_DRIVE','PD_WRITE')) {
            [Environment]::SetEnvironmentVariable($key, $null, 'Process')
        }
        Start-Process -FilePath $current -ArgumentList $launchArgs
    } catch {
        [IO.File]::Replace($backup, $current, $next)
        throw
    }
    Remove-Item -LiteralPath $backup -ErrorAction SilentlyContinue
} catch {
    [void][Windows.Forms.MessageBox]::Show('Không thể hoàn tất cập nhật. Hãy mở lại PhotoDrive hoặc tải bản mới từ GitHub.', 'PhotoDrive')
} finally {
    if (Test-Path -LiteralPath $next) { Remove-Item -LiteralPath $next -ErrorAction SilentlyContinue }
}
