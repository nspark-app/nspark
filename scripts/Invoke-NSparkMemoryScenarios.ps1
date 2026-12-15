#requires -Version 7.2
[CmdletBinding()]
param(
    [Parameter(Mandatory)][ValidateNotNullOrEmpty()][string]$Conditions,
    [ValidateSet('cold-idle', 'plugin', 'control-window', 'control-process', 'control-loop')][string[]]$Scenarios = @('cold-idle', 'plugin'),
    [switch]$Standalone,
    [ValidateRange(1, 20)][int]$Rounds = 3,
    [ValidateRange(1, 120)][int]$Samples = 60,
    [ValidateRange(100, 1000)][int]$IntervalMs = 1000,
    [ValidateRange(0, 119)][int]$WarmupSamples = 10,
    [string]$OutputDirectory = [System.IO.Path]::GetTempPath()
)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'
if (!$IsWindows) { throw '采样需要 Windows 原生测试后端。' }
if ($WarmupSamples -ge $Samples) { throw '稳定区间至少需要一个样本。' }
if ($Scenarios.Count -ne @($Scenarios | Sort-Object -Unique).Count) { throw '不能重复选择同一工况。' }
if (!$Standalone -and ($Scenarios -contains 'control-process' -or $Scenarios -contains 'control-loop')) {
    throw '进程与消息循环对照需要 -Standalone。'
}

$repository = Split-Path -Parent $PSScriptRoot
$commit = git -C $repository rev-parse HEAD
if ($LASTEXITCODE -ne 0) { throw '无法读取本次构建的 Git 提交。' }
$changes = git -C $repository status --porcelain --untracked-files=normal
if ($LASTEXITCODE -ne 0) { throw '无法读取工作区状态。' }
if ($changes) { $commit += ' (dirty)' }
$goVersion = go version
if ($LASTEXITCODE -ne 0) { throw '无法读取 Go 版本。' }
$nsgoVersion = nsgo version
if ($LASTEXITCODE -ne 0) { throw '无法读取 NSGo 版本。' }
$build = "$commit | $goVersion | $nsgoVersion | windows integration test"
$output = Join-Path (Resolve-Path -LiteralPath $OutputDirectory).Path ("nspark-memory-" + [guid]::NewGuid().ToString('N'))
[void][System.IO.Directory]::CreateDirectory($output)
Write-Host "采样目录 $output"
$executable = ''
if ($Standalone) {
    $executable = Join-Path $output 'memory.test.exe'
    go -C $repository test -c -mod=readonly -tags=integration -ldflags '-s -w -X github.com/nsgo-dev/nsgo/core.appID=dev.nspark.test.memory' -o $executable ./internal/app
    if ($LASTEXITCODE -ne 0) { throw '独立测试程序构建失败。' }
    $build += ' | standalone message loop'
}

for ($round = 1; $round -le $Rounds; $round++) {
    foreach ($name in $Scenarios) {
        $scenario = $name.ToLowerInvariant()
        $fixture = switch ($scenario) {
            'plugin' {
                $action = if ($Standalone) { '写入存储回执' } else { '点击一次' }
                "内嵌 TSX 计数器，$action，系统设置索引，关闭市场自动刷新，无应用扫描"
            }
            'cold-idle' { '空安装根，启动器搜索页，系统设置索引，关闭市场自动刷新，无应用扫描' }
            'control-window' { '同一测试程序，仅打开 800×520 的 NSGo 文本窗口' }
            'control-process' { '进入 NSGo 消息循环前的独立测试进程' }
            'control-loop' { '独立 NSGo 消息循环，不创建应用窗口与托盘' }
        }
        $directory = Join-Path $output "$round-$scenario"
        [void][System.IO.Directory]::CreateDirectory($directory)
        $job = Start-Job -WorkingDirectory $repository -ArgumentList $directory, $scenario, $executable -ScriptBlock {
            param($Directory, $Scenario, $Executable)
            [Console]::OutputEncoding = [System.Text.Encoding]::UTF8
            if ($Executable) {
                $env:APPDATA = $Directory
                $env:LOCALAPPDATA = $Directory
                $env:NSPARK_MEMORY_RUN_DIR = $Directory
                $env:NSPARK_MEMORY_SCENARIO = $Scenario
                & $Executable '-test.run=^TestStandaloneMemoryScenario$' '-test.timeout=4m' 2>&1 | ForEach-Object { $_.ToString() }
            } else {
                $env:GOFLAGS = '-mod=readonly -tags=integration'
                nsgo test -target windows -timeout 4m -run '^TestNativeMemoryScenario$' `
                    -env "NSPARK_MEMORY_RUN_DIR=$Directory" -env "NSPARK_MEMORY_SCENARIO=$Scenario" ./internal/app 2>&1 |
                    ForEach-Object { $_.ToString() }
            }
            if ($LASTEXITCODE -ne 0) { throw "原生测试失败，退出码 $LASTEXITCODE" }
        }
        try {
            $deadline = [datetime]::UtcNow.AddMinutes(2)
            do {
                if ($job.State -ne 'Running') {
                    Receive-Job -Job $job -Wait | Out-Host
                    throw '测试在就绪前退出。'
                }
                if ([datetime]::UtcNow -ge $deadline) { throw '等待原生测试就绪超时。' }
                Start-Sleep -Milliseconds 150
                $ready = @(Get-ChildItem -LiteralPath $directory -Directory -Filter 'ready-*')
            } until ($ready.Count -gt 0)
            if ($ready.Count -ne 1 -or $ready[0].Name -notmatch '^ready-([1-9][0-9]*)$') { throw '采样进程标识无效。' }
            $hostProcessId = [int]$Matches[1]
            $raw = & (Join-Path $PSScriptRoot 'Measure-NSparkMemory.ps1') `
                -HostProcessId $hostProcessId -Scenario $scenario -Build $build `
                -Conditions "$Conditions | 第 $round 轮 | $fixture" `
                -Samples $Samples -IntervalMs $IntervalMs -WarmupSamples $WarmupSamples
        } finally {
            [void][System.IO.Directory]::CreateDirectory((Join-Path $directory 'done'))
            try {
                if (!(Wait-Job -Job $job -Timeout 30)) { throw '测试进程未按时退出。' }
                Receive-Job -Job $job | Out-Host
                if ($job.State -ne 'Completed') { throw '测试进程未正常完成。' }
            } finally {
                Remove-Job -Job $job -Force
            }
        }
        $report = $raw | ConvertFrom-Json
        $runtime = Get-Content -Raw -LiteralPath (Join-Path $directory 'runtime.json') | ConvertFrom-Json
        if ($runtime.pid -ne $hostProcessId) { throw '运行时与采样进程标识不匹配。' }
        $raw | Set-Content -LiteralPath (Join-Path $directory 'report.json') -Encoding utf8
        [pscustomobject]@{
            Round = $round
            Scenario = $scenario
            StableP50Bytes = $report.StableAccountedHostBytes.P50
            StableP95Bytes = $report.StableAccountedHostBytes.P95
            PeakBytes = $report.AccountedHostBytes.Peak
            StablePrivateWorkingSetP50Bytes = $report.StableAccountedPrivateWorkingSetBytes.P50
            StablePrivateWorkingSetP95Bytes = $report.StableAccountedPrivateWorkingSetBytes.P95
            PeakPrivateWorkingSetBytes = $report.AccountedPrivateWorkingSetBytes.Peak
            GoRuntimeEndBytes = $runtime.after.runtimeBytes
            AllDirectChildrenIdentified = $report.AllDirectChildrenIdentified
        }
    }
}
