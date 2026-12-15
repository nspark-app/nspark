#requires -Version 7.2

Describe 'NSpark Windows Private Bytes 与专用工作集采样' {
    BeforeEach {
        $script:measure = Join-Path $PSScriptRoot 'Measure-NSparkMemory.ps1'
        $script:options = @{
            HostProcessId = 20
            Scenario = 'plugin'
            Build = 'fixture'
            Conditions = '隔离样本'
            Samples = 1
            IntervalMs = 100
        }
        $script:fixture = @{ Iteration = 0; Reuse = 0; Confirm = $false; Missing = 0; Duplicate = 0; Changed = 0 }
        Mock Start-Sleep {}
        Mock Get-CimInstance {
            param($ClassName)
            if ($ClassName -eq 'Win32_PerfRawData_PerfProc_Process') {
                foreach ($number in 23, 22, 21, 20) {
                    if ($number -eq $fixture.Missing) { continue }
                    if ($number -eq $fixture.Duplicate) { [pscustomobject]@{ IDProcess = $number; WorkingSetPrivate = 42 } }
                    [pscustomobject]@{
                        IDProcess = $number
                        WorkingSetPrivate = if ($number -eq 20) { 80 * $fixture.Iteration } else { $number }
                    }
                }
                return
            }
            if (!$fixture.Confirm) { $fixture.Iteration++ }
            $fixture.Confirm = !$fixture.Confirm
            foreach ($number in 20, 21, 22, 23, 24) {
                $start = [datetime]::new(2026, 12, 1, 0, 0, $number)
                if ($number -eq 24) { $start = $start.AddDays(-1) }
                if (!$fixture.Confirm -and $number -eq $fixture.Changed) { $start = $start.AddMinutes(1) }
                if ($number -eq $fixture.Reuse -and $fixture.Iteration -gt 1) { $start = $start.AddDays(1) }
                [pscustomobject]@{
                    ProcessId = $number
                    ParentProcessId = if ($number -eq 20) { 10 } else { 20 }
                    CreationDate = $start
                    ExecutablePath = 'C:\fixture\same-name.exe'
                    PrivatePageCount = if ($number -eq 20) { 100 * $fixture.Iteration } else { $number }
                }
            }
        }
    }

    It '分开统计宿主、已登记子进程和插件辅助程序，忽略早于宿主的进程' {
        $report = & $script:measure @options -HostChildId 21,23 -PluginHelper @{22 = 'dev.fixture.tool'} | ConvertFrom-Json
        $report.AllDirectChildrenIdentified | Should Be $true
        $report.Series.Count | Should Be 1
        $report.Series[0].Processes.Count | Should Be 4
        $report.Series[0].Processes[2].PluginId | Should Be 'dev.fixture.tool'
        $report.Series[0].HostChildren | Should Be 44
        $report.Series[0].PluginHelpers | Should Be 22
        $report.AccountedHostBytes.Peak | Should Be 144
        $report.Series[0].AccountedPrivateWorkingSetBytes | Should Be 124
        $report.AccountedPrivateWorkingSetBytes.Peak | Should Be 124
        $report.Series[0].PrivateWorkingSetByRole.'plugin-helper' | Should Be 22
        $report.Series[0].Processes[0].PrivateWorkingSetBytes | Should Be 80
    }

    It '对未知归属保留原始数值，按最近秩统计全程与稳定区间' {
        $script:options.Samples = 20
        $report = & $script:measure @options -WarmupSamples 10 | ConvertFrom-Json
        $report.AllDirectChildrenIdentified | Should Be $false
        $report.Series[0].Unknown | Should Be 66
        $report.AccountedHostBytes.P50 | Should Be 1000
        $report.AccountedHostBytes.P95 | Should Be 1900
        $report.AccountedHostBytes.Peak | Should Be 2000
        $report.StableAccountedHostBytes.Samples | Should Be 10
        $report.StableAccountedHostBytes.Min | Should Be 1100
        $report.StableAccountedHostBytes.P50 | Should Be 1500
        $report.StableAccountedPrivateWorkingSetBytes.Samples | Should Be 10
        $report.StableAccountedPrivateWorkingSetBytes.P50 | Should Be 1200
        $report.AccountedPrivateWorkingSetBytes.P95 | Should Be 1520
    }

    It '拒绝缺失和重复的计数器以及采样期间被复用的 PID' {
        $script:fixture.Missing = 21
        { & $script:measure @options } | Should Throw '专用工作集缺失'
        $script:fixture.Missing = 0
        $script:fixture.Changed = 20
        { & $script:measure @options } | Should Throw '身份发生变化'
        $script:fixture.Duplicate = 23
        { & $script:measure @options } | Should Throw '计数器无效'
    }

    It '同名子进程复用 PID 时不继承登记' {
        $script:options.Samples = 2
        $script:fixture.Reuse = 21
        $report = & $script:measure @options -HostChildId 21 | ConvertFrom-Json
        $report.Series[0].HostChildren | Should Be 21
        $report.Series[1].HostChildren | Should Be 0
        $report.Series[1].Unknown | Should Be 66
    }

    It '保留独立对照窗口的工况标识和预热后的统计' {
        $script:options.Scenario = 'control-window'
        $script:options.Samples = 2
        $report = & $script:measure @options -WarmupSamples 1 | ConvertFrom-Json
        $report.Scenario | Should Be 'control-window'
        $report.StableAccountedHostBytes.Samples | Should Be 1
        $report.StableAccountedHostBytes.Peak | Should Be 200
    }

    It '宿主身份变化、重复登记、缺少登记进程或稳定区间为空时中止' {
        $script:options.Samples = 2
        $script:fixture.Reuse = 20
        { & $script:measure @options } | Should Throw '宿主进程身份发生变化'
        { & $script:measure @options -HostChildId 21 -PluginHelper @{21 = 'dev.fixture.tool'} } | Should Throw '不能重复登记'
        { & $script:measure @options -HostChildId 30 } | Should Throw '已有登记 PID'
        { & $script:measure @options -WarmupSamples 2 } | Should Throw '稳定区间'
    }
}
