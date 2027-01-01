# This test uses only a fresh, disposable GitHub-hosted Windows account.
$ErrorActionPreference = 'Stop'
if ($env:GITHUB_ACTIONS -ne 'true' -or $env:RUNNER_ENVIRONMENT -ne 'github-hosted') {
    throw 'Only run this test on a disposable GitHub-hosted Windows runner'
}
$key = 'HKCU:\Software\Microsoft\Edge\NativeMessagingHosts\local.icloud.mail'
if (Test-Path -LiteralPath $key) { throw 'MAIL is already registered' }

$base = Join-Path $env:RUNNER_TEMP "MAIL 测试 $([guid]::NewGuid())"
$dir = Join-Path $base 'MAIL-iCloud'
$extension = Join-Path $dir 'extension'
$manifest = Join-Path $dir 'native-host.json'
$exe = Join-Path $base 'MAIL.exe'
New-Item -ItemType Directory -Path $base | Out-Null
Copy-Item -LiteralPath 'dist/MAIL.exe' -Destination $exe

function Test-MailLaunch([bool]$first) {
    $marker = "test-$([guid]::NewGuid())"
    Set-Clipboard -Value $marker
    $start = [System.Diagnostics.ProcessStartInfo]::new($exe)
    $start.UseShellExecute = $false
    $start.WorkingDirectory = $base
    # Exercise the missing-browser fallback without touching an Edge profile.
    foreach ($name in 'LOCALAPPDATA','ProgramFiles','ProgramFiles(x86)') {
        $start.Environment[$name] = $base
    }
    $process = [System.Diagnostics.Process]::Start($start)
    try {
        $limit = [datetime]::UtcNow.AddSeconds(25)
        do {
            Start-Sleep -Milliseconds 250
            $process.Refresh()
            if ($process.HasExited) { throw "Setup exited before showing instructions" }
            $shown = $process.MainWindowHandle -ne [IntPtr]::Zero
        } until ($shown -or [datetime]::UtcNow -gt $limit)
        if (!$shown) { throw 'Setup did not show instructions' }
        $expected = if ($first) { $extension } else { $marker }
        if ((Get-Clipboard -Raw) -cne $expected) { throw 'Unexpected clipboard state' }
        if ((Get-Item -LiteralPath $key).GetValue('') -ne $manifest) { throw 'Missing native host registration' }
        if ((Get-Content -LiteralPath $manifest -Raw | ConvertFrom-Json).path -ne (Join-Path $dir 'MAIL.exe')) {
            throw 'Unexpected registered binary'
        }
        if ((Get-FileHash -LiteralPath $exe).Hash -ne (Get-FileHash -LiteralPath (Join-Path $dir 'MAIL.exe')).Hash) {
            throw 'Unexpected executable content'
        }
        foreach ($source in Get-ChildItem -Path 'cmd/mail/edge' -File) {
            $file = Join-Path $extension $source.Name
            if ((Get-FileHash -LiteralPath $file).Hash -ne (Get-FileHash -LiteralPath $source.FullName).Hash) {
                throw "Different embedded file $($source.Name)"
            }
        }
    } finally {
        if (!$process.HasExited) {
            $null = $process.CloseMainWindow()
            if (!$process.WaitForExit(3000)) { $process.Kill(); $process.WaitForExit() }
        }
        $process.Dispose()
    }
}
Test-MailLaunch $true
Test-MailLaunch $false
Write-Output 'Verified standalone setup, Unicode clipboard, registration, embedded files and repeat launch.'

# Test the same installed extension against an isolated sample mailbox.
function Test-MailReader {
    $mock = Join-Path $base 'ReaderTest.exe'
    go test -c -tags reader_smoke -o $mock ./cmd/mail
    if ($LASTEXITCODE -ne 0) { throw 'Could not build the reader fixture' }
    & $mock '-test.v' '-test.run' '^Test(ImageTunnel|SyntheticImageIP|PictureQueueOnlyIncludesArtwork)'
    if ($LASTEXITCODE -ne 0) { throw 'Image routing test failed' }
    $testHost = Get-Content -LiteralPath $manifest -Raw | ConvertFrom-Json
    $testHost.path = $mock
    $testHost | ConvertTo-Json | Set-Content -LiteralPath $manifest -Encoding utf8NoBOM
    Copy-Item -LiteralPath 'tools/check-reader.cjs' -Destination $base
    npm install --prefix $base --ignore-scripts --no-audit --no-fund playwright-core@1.56.1
    if ($LASTEXITCODE -ne 0) { throw 'Could not prepare browser test' }
    node (Join-Path $base 'check-reader.cjs')
    if ($LASTEXITCODE -ne 0) { throw 'Edge reader test failed' }
}
Test-MailReader
