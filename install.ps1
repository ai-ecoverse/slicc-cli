& {
  Set-StrictMode -Off
  $ErrorActionPreference = 'Stop'
  $ProgressPreference = 'SilentlyContinue'
  $PSNativeCommandUseErrorActionPreference = $false
  $state = @{ file = [bool]({}.File); launching = $false; part = $null; made = $null; installed = $false; hold = $null; testKey = $null }
  $repo = 'ai-ecoverse/slicc-cli'

  function Say([string]$msg) {
    if ($state.launching) { [Console]::Error.WriteLine($msg) } else { Write-Host $msg }
  }

  function Fail([string]$msg) {
    if ($state.file) {
      [Console]::Error.WriteLine("slicc install: $msg")
      exit 1
    }
    throw "slicc install: $msg"
  }

  function Usage {
    @"
Install slicc on Windows from the GitHub releases of $repo.

  irm https://get.sliccy.ai/slicc.ps1 | iex
  & ([scriptblock]::Create((irm https://get.sliccy.ai/slicc.ps1))) [options]
  & ([scriptblock]::Create((irm https://get.sliccy.ai/slicc.ps1))) [options] [--] <slicc arguments>

If get.sliccy.ai can't be reached, use the release URL directly:

  irm https://github.com/$repo/releases/latest/download/install.ps1 | iex

The piped form takes no options: set `$env:VERSION or `$env:INSTALL_DIR first,
or use the scriptblock form.

Options:
  -Version X   install release X (default: the latest release; env VERSION)
  -Dir D       install into D (default: %LOCALAPPDATA%\Programs\slicc; env INSTALL_DIR)
  -Help        print this help

The first argument that isn't one of these options, or everything after --,
goes to slicc: after a good install the script runs the installed slicc with
them. PowerShell drops a bare -- before a scriptblock's arguments, so quote it
there ('--'). As in

  & ([scriptblock]::Create((irm https://get.sliccy.ai/slicc.ps1))) <join-url> cdp --port 9333

A join URL goes to slicc on stdin (as -), out of slicc's argv.
"@
  }

  function Get-Arch {
    $native = $null
    try {
      $native = (Get-ItemProperty -LiteralPath 'HKLM:\SYSTEM\CurrentControlSet\Control\Session Manager\Environment' -Name PROCESSOR_ARCHITECTURE).PROCESSOR_ARCHITECTURE
    } catch {
      $native = $null
    }
    if (-not $native) { $native = $env:PROCESSOR_ARCHITEW6432 }
    if (-not $native) { $native = $env:PROCESSOR_ARCHITECTURE }
    switch ($native) {
      'AMD64' { return 'amd64' }
      'ARM64' { return 'arm64' }
    }
    Fail "the $native CPU isn't supported; slicc ships for amd64 and arm64"
  }

  function Get-Bytes([string]$url) {
    for ($n = 1; ; $n++) {
      try {
        $r = Invoke-WebRequest -UseBasicParsing -Uri $url
        return , $r.RawContentStream.ToArray()
      } catch {
        $code = 0
        try { $code = [int]$_.Exception.Response.StatusCode } catch { $code = 0 }
        if ($n -ge 3 -or ($code -ge 400 -and $code -lt 500)) {
          if ($code) { Fail "downloading $url failed (HTTP $code); nothing was installed" }
          Fail "downloading $url failed ($($_.Exception.Message)); nothing was installed"
        }
        Start-Sleep -Seconds $n
      }
    }
  }

  function Get-Sha256($data) {
    $sha = [Security.Cryptography.SHA256]::Create()
    try {
      if ($data -is [IO.Stream]) { $sum = $sha.ComputeHash($data) } else { $sum = $sha.ComputeHash([byte[]]$data) }
    } finally {
      $sha.Dispose()
    }
    return (($sum | ForEach-Object { $_.ToString('x2') }) -join '')
  }

  function Get-FileSha256([string]$path) {
    $stream = New-Object IO.FileStream($path, [IO.FileMode]::Open, [IO.FileAccess]::Read, [IO.FileShare]::Read)
    try { return Get-Sha256 $stream } finally { $stream.Dispose() }
  }

  function Get-Version([string]$exe) {
    $ErrorActionPreference = 'Continue'
    try {
      $out = @(& $exe --version 2>$null)
      if ($LASTEXITCODE -ne 0) { return '' }
      return (($out | ForEach-Object { [string]$_ }) -join "`n").Trim()
    } catch {
      return ''
    }
  }

  function Get-Entries([string]$list, [bool]$expand) {
    $seen = @()
    $cur = ''
    $quoted = $false
    foreach ($c in ($list + ';').ToCharArray()) {
      if ($c -eq [char]'"') { $quoted = -not $quoted; continue }
      if ($c -eq [char]';' -and -not $quoted) {
        $e = $cur.Trim()
        $cur = ''
        if (-not $e) { continue }
        if ($expand) { $e = [Environment]::ExpandEnvironmentVariables($e) }
        $seen += $e.TrimEnd('\')
        continue
      }
      $cur += $c
    }
    return , $seen
  }

  function Read-PathValue($key) {
    if (-not $key -or -not (@($key.GetValueNames()) -contains 'Path')) { return @{ kind = [Microsoft.Win32.RegistryValueKind]::ExpandString; raw = '' } }
    $kind = $key.GetValueKind('Path')
    $raw = $key.GetValue('Path', $null, [Microsoft.Win32.RegistryValueOptions]::DoNotExpandEnvironmentNames)
    return @{ kind = $kind; raw = $raw }
  }

  function Add-UserPath([string]$dir) {
    $want = $dir.TrimEnd('\')
    $where = 'Environment'
    if ($state.testKey) { $where = $state.testKey }
    if ($dir.Contains(';')) { return "didn't add $dir to your user PATH: its name has a ';', which PATH can't hold; add it yourself" }
    $string = [Microsoft.Win32.RegistryValueKind]::String
    $expand = [Microsoft.Win32.RegistryValueKind]::ExpandString
    $key = [Microsoft.Win32.Registry]::CurrentUser.CreateSubKey($where)
    try {
      $user = Read-PathValue $key
      if ($user.kind -ne $string -and $user.kind -ne $expand) { return "didn't add $dir to your user PATH: HKCU\$where\Path is a $($user.kind) value, not a string; add it yourself" }
      if ($user.kind -eq $expand -and $dir.Contains('%')) { return "didn't add $dir to your user PATH: its name has a '%', which your PATH would expand; add it yourself" }
      $raw = [string]$user.raw
      if ((Get-Entries $raw ($user.kind -eq $expand)) -contains $want) { return '' }
      $mkey = $null
      try { $mkey = [Microsoft.Win32.Registry]::LocalMachine.OpenSubKey('SYSTEM\CurrentControlSet\Control\Session Manager\Environment') } catch { $mkey = $null }
      try {
        $machine = Read-PathValue $mkey
        if (($machine.kind -eq $string -or $machine.kind -eq $expand) -and (Get-Entries ([string]$machine.raw) ($machine.kind -eq $expand)) -contains $want) { return '' }
      } finally {
        if ($mkey) { $mkey.Close() }
      }
      $sep = if ($raw -eq '' -or $raw.EndsWith(';')) { '' } else { ';' }
      $key.SetValue('Path', $raw + $sep + $dir, $user.kind)
    } finally {
      $key.Close()
    }
    $ping = 'slicc-install-' + [guid]::NewGuid().ToString('N')
    [Environment]::SetEnvironmentVariable($ping, '1', 'User')
    [Environment]::SetEnvironmentVariable($ping, [NullString]::Value, 'User')
    return "added $dir to your user PATH; terminals opened from now on find slicc"
  }

  function Set-InPlace([string]$stage, [string]$target, [string]$want) {
    $backup = $null
    if (Test-Path -LiteralPath $target -PathType Leaf) {
      do { $backup = "$target.old-" + [guid]::NewGuid().ToString('N').Substring(0, 12) } while (Test-Path -LiteralPath $backup)
      $tries = 0
      try {
        while ($true) {
          try {
            [IO.File]::Replace($stage, $target, $backup)
            break
          } catch {
            $tries++
            if ($tries -ge 10 -or -not (Test-Path -LiteralPath $target -PathType Leaf) -or (Test-Path -LiteralPath $backup) -or -not (Test-Path -LiteralPath $stage -PathType Leaf)) { throw }
            Start-Sleep -Milliseconds 500
          }
        }
      } catch {
        $why = $_.Exception.Message
        if (-not (Test-Path -LiteralPath $target) -and (Test-Path -LiteralPath $backup -PathType Leaf)) {
          try { [IO.File]::Move($backup, $target) } catch { Fail "couldn't replace $target, nor put it back: the old slicc is at $backup" }
        }
        Fail "couldn't replace $target ($why); it is unchanged and nothing was installed"
      }
    } else {
      $tries = 0
      while ($true) {
        try {
          [IO.File]::Move($stage, $target)
          break
        } catch {
          $tries++
          if ($tries -ge 10 -or (Test-Path -LiteralPath $target) -or -not (Test-Path -LiteralPath $stage -PathType Leaf)) { Fail "couldn't move slicc into place as $target ($($_.Exception.Message)); nothing was installed" }
          Start-Sleep -Milliseconds 500
        }
      }
    }
    $state.part = $null
    if ($state.testKey -and $env:SLICC_INSTALL_TEST_TAMPER -eq '1') { [IO.File]::AppendAllText($target, 'tampered') }
    $got = ''
    try {
      $state.hold = New-Object IO.FileStream($target, [IO.FileMode]::Open, [IO.FileAccess]::Read, [IO.FileShare]::Read)
      $got = Get-Sha256 $state.hold
    } catch {
      $got = ''
    }
    if ($got -cne $want) {
      if ($state.hold) { $state.hold.Dispose(); $state.hold = $null }
      if ($backup) {
        try { [IO.File]::Replace($backup, $target, [NullString]::Value) } catch { Fail "$target changed while it was put in place and is not the checked slicc; the old slicc couldn't be put back and is at $backup" }
        Fail "$target changed while it was put in place; the old slicc is back and nothing was installed"
      }
      try { [IO.File]::Delete($target) } catch { Fail "$target changed while it was put in place and is not the checked slicc, and couldn't be deleted; delete it yourself" }
      Fail "$target changed while it was put in place; nothing was installed"
    }
    $state.installed = $true
    if ($backup) {
      try { [IO.File]::Delete($backup) } catch { Say "the old slicc is still running; it stays at $backup until it exits and slicc's next run removes it" }
    }
  }

  function Install([object[]]$argv) {
    $version = [string]$env:VERSION
    $dir = [string]$env:INSTALL_DIR
    $i = 0
    for (; $i -lt $argv.Count; $i++) {
      $a = [string]$argv[$i]
      if ($a -eq '--') { $i++; break }
      if ($a -notmatch '^--?[A-Za-z]') { break }
      if ($a -match '^(?:-h|-help|--help)$') { Usage; return }
      if ($a -match '^(?:--?(version|dir))(?:[:=](.*))?$') {
        $name = $Matches[1].ToLowerInvariant()
        $value = $Matches[2]
        $label = if ($name -eq 'version') { '-Version' } else { '-Dir' }
        if (-not $value) {
          if ($i + 1 -ge $argv.Count) { Fail "$label needs a value" }
          $i++
          $value = [string]$argv[$i]
        }
        if ($value -match '://') { Fail "the $label value looks like a URL; a join URL goes after the options, so give $label a value; nothing was installed" }
        if ($name -eq 'version') { $version = $value } else { $dir = $value }
        continue
      }
      [Console]::Error.WriteLine((Usage))
      $shown = if ($a -match '^(--?[A-Za-z][A-Za-z0-9-]{0,31})(?:$|[:=])') { $Matches[1] } else { 'an option' }
      Fail "unknown option $shown (slicc's own options go after --, quoted as '--' in PowerShell)"
    }
    $rest = @()
    if ($i -lt $argv.Count) { $rest = @($argv[$i..($argv.Count - 1)]) }
    if ($rest.Count -gt 0) { $state.launching = $true }
    for ($j = 1; $j -lt $rest.Count; $j++) {
      if (([string]$rest[$j]) -match '^\s*https?://[^/?#\s]+/join/[^/?#\s]+') { Fail "slicc's argument $($j + 1) looks like a join URL; a join URL has to be slicc's first argument, where it goes to slicc on stdin; nothing was installed" }
    }
    if ($env:SLICC_INSTALL_PATH_KEY) {
      if ($env:SLICC_INSTALL_PATH_KEY -notmatch '^Software\\slicc-install-it\\[0-9A-Za-z-]+$') { Fail "SLICC_INSTALL_PATH_KEY is for tests only and must name a key under HKCU\Software\slicc-install-it; nothing was installed" }
      $state.testKey = $env:SLICC_INSTALL_PATH_KEY
    }

    if ($PSVersionTable.PSVersion -lt [version]'5.1') { Fail "PowerShell $($PSVersionTable.PSVersion) is too old; use Windows PowerShell 5.1 or PowerShell 7" }
    if ($PSVersionTable.PSEdition -eq 'Core' -and -not $IsWindows) { Fail "install.ps1 is for Windows; on macOS and Linux run: curl -fsSL https://get.sliccy.ai/slicc | sh" }
    if ([Environment]::OSVersion.Version.Major -lt 10) { Fail "slicc needs Windows 10 or later" }

    $version = $version.Trim() -replace '^v', ''
    if ($version -and $version -notmatch '^[0-9]+\.[0-9]+\.[0-9]+(?:[-+][0-9A-Za-z.-]+)?$') { Fail "the version asked for isn't a release version like 1.2.3; nothing was installed" }
    if ($dir -match '://') { Fail "INSTALL_DIR looks like a URL; nothing was installed" }
    if (-not $dir) {
      if (-not $env:LOCALAPPDATA) { Fail "LOCALAPPDATA is not set; pass -Dir" }
      $dir = Join-Path $env:LOCALAPPDATA 'Programs\slicc'
    }
    $provider = $null
    $drive = $null
    try { $dir = $ExecutionContext.SessionState.Path.GetUnresolvedProviderPathFromPSPath($dir, [ref]$provider, [ref]$drive) } catch { $provider = $null }
    if (-not $provider -or $provider.Name -ne 'FileSystem') { Fail "the install folder isn't a file system path; nothing was installed" }
    $arch = Get-Arch
    $asset = "slicc-windows-$arch.exe"
    $base = if ($env:SLICC_INSTALL_BASE_URL) { $env:SLICC_INSTALL_BASE_URL.TrimEnd('/') } else { "https://github.com/$repo/releases" }
    $url = if ($version) { "$base/download/v$version" } else { "$base/latest/download" }
    try { [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor 3072 } catch { }

    Say "downloading $asset from $url"
    $sums = [Text.Encoding]::UTF8.GetString((Get-Bytes "$url/SHA256SUMS"))
    $bytes = Get-Bytes "$url/$asset"

    $want = $null
    foreach ($line in ($sums -split "`r?`n")) {
      $f = $line.Trim() -split '\s+', 2
      if ($f.Count -eq 2 -and ($f[1] -ceq $asset -or $f[1] -ceq "*$asset")) { $want = $f[0].ToLowerInvariant(); break }
    }
    if (-not $want) { Fail "SHA256SUMS has no entry for $asset; nothing was installed" }
    $got = Get-Sha256 $bytes
    if ($got -cne $want) { Fail "$asset doesn't match SHA256SUMS (expected $want, got $got); nothing was installed" }

    if (Test-Path -LiteralPath $dir -PathType Leaf) { Fail "$dir is a file; nothing was installed" }
    if (-not (Test-Path -LiteralPath $dir)) {
      try { [IO.Directory]::CreateDirectory($dir) | Out-Null } catch { Fail "can't create $dir; nothing was installed" }
      $state.made = $dir
    }
    $target = Join-Path $dir 'slicc.exe'
    if (Test-Path -LiteralPath $target -PathType Container) { Fail "$target is a directory; nothing was installed" }
    $stage = Join-Path $dir ('.slicc-' + [guid]::NewGuid().ToString('N').Substring(0, 12) + '.exe')
    try {
      $out = New-Object IO.FileStream($stage, [IO.FileMode]::CreateNew, [IO.FileAccess]::Write, [IO.FileShare]::None)
    } catch {
      Fail "can't write to $dir; nothing was installed"
    }
    $state.part = $stage
    try { $out.Write($bytes, 0, $bytes.Length); $out.Flush($true) } finally { $out.Dispose() }
    $hold = New-Object IO.FileStream($stage, [IO.FileMode]::Open, [IO.FileAccess]::Read, [IO.FileShare]::Read)
    try {
      if ((Get-Sha256 $hold) -cne $want) { Fail "the copy of $asset in $dir doesn't match SHA256SUMS; nothing was installed" }
      $installed = Get-Version $stage
    } finally {
      $hold.Dispose()
    }
    if ($installed -notmatch '^slicc \S+$') { Fail "the downloaded $asset doesn't run as slicc on this machine; nothing was installed" }
    if ($version -and $installed -cne "slicc $version") { Fail "the downloaded $asset says `"$installed`", not slicc $version; nothing was installed" }

    Set-InPlace $stage $target $want

    Say "installed $installed at $target"
    try {
      $said = Add-UserPath $dir
      if ($said) { Say $said }
    } catch {
      Say "couldn't add $dir to your user PATH ($($_.Exception.Message)); add it yourself"
    }
    if (-not $dir.Contains(';') -and (Get-Entries $env:Path $false) -notcontains $dir.TrimEnd('\')) { $env:Path = $env:Path.TrimEnd(';') + ';' + $dir }
    $first = Get-Command slicc -CommandType Application, ExternalScript -ErrorAction SilentlyContinue | Select-Object -First 1
    if ($first -and $first.Path -ne $target) { Say "another slicc comes first on PATH: $($first.Path)" }

    if ($rest.Count -eq 0) { return }
    $join = $null
    if (([string]$rest[0]) -match '://') {
      $join = [string]$rest[0]
      $rest[0] = '-'
    }
    $code = Start-Slicc $target $rest $join $state
    $global:LASTEXITCODE = $code
    if ($state.file) { exit $code }
  }

  function Format-Arg([string]$s) {
    if ($s -and $s -notmatch '[\s"]') { return $s }
    $out = '"'
    $slashes = 0
    foreach ($c in $s.ToCharArray()) {
      if ($c -eq [char]'\') { $slashes++; continue }
      if ($c -eq [char]'"') { $out += ('\' * ($slashes * 2 + 1)) + '"' }
      else { $out += ('\' * $slashes) + $c }
      $slashes = 0
    }
    return $out + ('\' * ($slashes * 2)) + '"'
  }

  function Start-Slicc([string]$exe, [object[]]$argv, [string]$join, $held) {
    $psi = New-Object System.Diagnostics.ProcessStartInfo
    $psi.FileName = $exe
    $psi.Arguments = (@($argv | ForEach-Object { Format-Arg ([string]$_) }) -join ' ')
    $psi.UseShellExecute = $false
    $here = Get-Location
    if ($here.Provider.Name -eq 'FileSystem') {
      $psi.WorkingDirectory = $here.ProviderPath
    } else {
      $psi.WorkingDirectory = (Get-Location -PSProvider FileSystem).ProviderPath
      Say "the current location, $here, isn't a folder; slicc starts in $($psi.WorkingDirectory)"
    }
    $psi.RedirectStandardInput = [bool]$join
    $restore = $null
    if ($join) {
      try {
        if ([Console]::InputEncoding.GetPreamble().Length -gt 0) {
          $restore = [Console]::InputEncoding
          [Console]::InputEncoding = New-Object System.Text.UTF8Encoding $false
        }
      } catch {
        $restore = $null
      }
    }
    try {
      $p = [Diagnostics.Process]::Start($psi)
    } finally {
      if ($restore) { try { [Console]::InputEncoding = $restore } catch { } }
      if ($held.hold) { $held.hold.Dispose(); $held.hold = $null }
    }
    try {
      if ($join) {
        $line = [Text.Encoding]::UTF8.GetBytes($join + "`n")
        $p.StandardInput.BaseStream.Write($line, 0, $line.Length)
        $p.StandardInput.Close()
      }
      while (-not $p.WaitForExit(200)) { }
      return $p.ExitCode
    } finally {
      $p.Dispose()
    }
  }

  try {
    Install $args
  } finally {
    if ($state.hold) { $state.hold.Dispose() }
    if ($state.part) { try { [IO.File]::Delete($state.part) } catch { } }
    if ($state.made -and -not $state.installed) { try { [IO.Directory]::Delete($state.made, $false) } catch { } }
  }
} @args
