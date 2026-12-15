#requires -Version 7.2
[CmdletBinding()]
param(
    [Parameter(Mandatory)][ValidateRange(1, 2147483647)][int]$HostProcessId,
    [Parameter(Mandatory)][ValidateSet('cold-idle', 'plugin', 'control-window', 'control-process', 'control-loop')][string]$Scenario,
    [Parameter(Mandatory)][ValidateNotNullOrEmpty()][string]$Build,
    [Parameter(Mandatory)][ValidateNotNullOrEmpty()][string]$Conditions,
    [ValidateRange(1, 86400)][int]$Samples = 60,
    [ValidateRange(100, 60000)][int]$IntervalMs = 1000,
    [ValidateRange(0, 86399)][int]$WarmupSamples = 0,
    [int[]]$HostChildId = @(),
    [hashtable]$PluginHelper = @{}
)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'
if (!$IsWindows) { throw '仅支持 Windows 内存采样。' }
if ($WarmupSamples -ge $Samples) { throw '稳定区间至少需要一个样本。' }

# 从指定宿主开始，只查询该宿主及其直接子进程，不采集命令行或环境变量。
function Read-NSparkProcesses {
    Get-CimInstance -ClassName Win32_Process -Filter "ProcessId = $HostProcessId OR ParentProcessId = $HostProcessId" `
        -Property ProcessId, ParentProcessId, CreationDate, ExecutablePath, PrivatePageCount
}

# 同名进程的性能计数器实例名会变化，始终按 PID 匹配并复核创建时间。
function Read-NSparkPrivateWorkingSets($Processes) {
    $filter = ($Processes | ForEach-Object { "IDProcess = $([int]$_.ProcessId)" }) -join ' OR '
    $counters = Get-CimInstance -ClassName Win32_PerfRawData_PerfProc_Process -Filter $filter -Property IDProcess, WorkingSetPrivate
    $result = @{}
    foreach ($counter in $counters) {
        $number = [int]$counter.IDProcess
        if ($null -eq $counter.WorkingSetPrivate -or $result.ContainsKey($number)) {
            throw "进程 $number 的专用工作集计数器无效。"
        }
        $result.Add($number, [long]$counter.WorkingSetPrivate)
    }
    $confirmed = @{}
    foreach ($process in (Read-NSparkProcesses)) { $confirmed[[int]$process.ProcessId] = $process.CreationDate }
    foreach ($process in $Processes) {
        $number = [int]$process.ProcessId
        if (!$result.ContainsKey($number) -or $confirmed[$number] -ne $process.CreationDate) {
            throw "进程 $number 的专用工作集缺失或进程身份发生变化。"
        }
    }
    return $result
}

function Get-NSparkDistribution([long[]]$Values) {
    $ordered = @($Values | Sort-Object)
    [ordered]@{
        Samples = $ordered.Count
        Min = $ordered[0]
        P50 = $ordered[[math]::Ceiling($ordered.Count * 0.50) - 1]
        P95 = $ordered[[math]::Ceiling($ordered.Count * 0.95) - 1]
        Peak = $ordered[-1]
    }
}

# 只信任采样开始时显式登记的子进程。未知子进程单列，避免误报完整的宿主总量。
$roles = @{ $HostProcessId = 'host' }
foreach ($childId in $HostChildId) {
    if ($childId -le 0) { throw '子进程 PID 无效。' }
    if ($roles.ContainsKey($childId)) { throw '不能重复登记同一 PID。' }
    $roles.Add($childId, 'host-child')
}
foreach ($childId in $PluginHelper.Keys) {
    if ($childId -isnot [int] -or $childId -le 0 -or [string]::IsNullOrWhiteSpace($PluginHelper[$childId])) {
        throw '辅助程序登记需要整数 PID 和所属插件 ID。'
    }
    if ($roles.ContainsKey($childId)) { throw '不能重复登记同一 PID。' }
    $roles.Add($childId, 'plugin-helper')
}

$identities = @{}
$clock = [System.Diagnostics.Stopwatch]::StartNew()
$series = for ($index = 0; $index -lt $Samples; $index++) {
    $delay = [long]$index * $IntervalMs - $clock.ElapsedMilliseconds
    if ($delay -gt 0) { Start-Sleep -Milliseconds $delay }
    $captured = [datetime]::UtcNow
    $processes = @(Read-NSparkProcesses)
    $root = @($processes | Where-Object ProcessId -EQ $HostProcessId)
    if ($root.Count -ne 1) { throw '宿主已退出，采样中止。' }
    # 父 PID 可能已被复用，排除早于宿主创建的旧进程。
    $processes = @($processes | Where-Object { $null -eq $_.CreationDate -or $_.CreationDate -ge $root[0].CreationDate })
    $resident = Read-NSparkPrivateWorkingSets $processes
    $totals = @{ 'host' = 0L; 'host-child' = 0L; 'plugin-helper' = 0L; 'unknown' = 0L }
    $workingSets = $totals.Clone()
    $complete = $true
    $rows = foreach ($process in $processes) {
        $processId = [int]$process.ProcessId
        if ($null -eq $process.CreationDate -or $null -eq $process.PrivatePageCount) {
            throw "进程 $processId 的采样信息不完整。"
        }
        $start = $process.CreationDate.ToUniversalTime().ToString('o')
        $identity = "$start|$($process.ExecutablePath)"
        if ($index -eq 0 -and $roles.ContainsKey($processId)) {
            if (!$process.ExecutablePath) { throw "无法核对已登记进程 $processId 的映像路径。" }
            $identities.Add($processId, $identity)
        }
        $role = 'unknown'
        if ($identities[$processId] -eq $identity) {
            $role = $roles[$processId]
        } elseif ($processId -eq $HostProcessId) {
            throw '宿主进程身份发生变化，采样中止。'
        } else {
            $complete = $false
        }
        $bytes = [long]$process.PrivatePageCount
        $totals[$role] += $bytes
        $workingSets[$role] += $resident[$processId]
        [ordered]@{
            PID = $processId
            ParentPID = [int]$process.ParentProcessId
            StartedUtc = $start
            Image = $process.ExecutablePath
            Role = $role
            PluginId = if ($role -eq 'plugin-helper') { $PluginHelper[$processId] }
            PrivateBytes = $bytes
            PrivateWorkingSetBytes = $resident[$processId]
        }
    }
    if ($index -eq 0 -and $identities.Count -ne $roles.Count) {
        throw '已有登记 PID 不属于本次宿主的直接子进程。'
    }
    [pscustomobject]@{
        TimeUtc = $captured.ToString('o')
        Host = $totals.host
        HostChildren = $totals['host-child']
        PluginHelpers = $totals['plugin-helper']
        Unknown = $totals.unknown
        AccountedHostBytes = $totals.host + $totals['host-child']
        AllDirectChildrenIdentified = $complete
        PrivateWorkingSetByRole = $workingSets
        AccountedPrivateWorkingSetBytes = $workingSets.host + $workingSets['host-child']
        Processes = @($rows)
    }
}

$series = @($series)
$values = @($series.AccountedHostBytes)
$residentValues = @($series.AccountedPrivateWorkingSetBytes)
[ordered]@{
    Scenario = $Scenario
    Build = $Build
    Conditions = $Conditions
    Windows = [System.Environment]::OSVersion.Version.ToString()
    IntervalMs = $IntervalMs
    WarmupSamples = $WarmupSamples
    AllDirectChildrenIdentified = $series.AllDirectChildrenIdentified -notcontains $false
    AccountedHostBytes = Get-NSparkDistribution $values
    StableAccountedHostBytes = Get-NSparkDistribution ($values | Select-Object -Skip $WarmupSamples)
    AccountedPrivateWorkingSetBytes = Get-NSparkDistribution $residentValues
    StableAccountedPrivateWorkingSetBytes = Get-NSparkDistribution ($residentValues | Select-Object -Skip $WarmupSamples)
    Series = $series
} | ConvertTo-Json -Depth 6
