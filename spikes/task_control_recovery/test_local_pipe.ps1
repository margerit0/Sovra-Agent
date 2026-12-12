#requires -Version 7.2
using namespace System.IO.Pipes
using namespace System.Threading

# ADR 005：只验证临时管道的可达性，不连接 Sovra，不接受控制指令。
$ErrorActionPreference = 'Stop'
if (-not $IsWindows) { throw 'This trial targets Windows named pipes.' }

$name = 'sovra-trial-' + [guid]::NewGuid().ToString('N')
$options = [PipeOptions]::CurrentUserOnly -bor [PipeOptions]::Asynchronous
$pipe = [NamedPipeServerStream]::new($name, [PipeDirection]::In, 1, [PipeTransmissionMode]::Byte, $options)
$deadline = [CancellationTokenSource]::new([TimeSpan]::FromSeconds(15))
$job = $null
try {
    # Start-Job 使用独立进程。子进程没有任何工单身份或人工确认。
    $job = Start-Job -ArgumentList $name -ScriptBlock {
        param($name)
        $ErrorActionPreference = 'Stop'
        $client = [IO.Pipes.NamedPipeClientStream]::new('.', $name, [IO.Pipes.PipeDirection]::Out)
        try {
            $client.Connect(5000)
            $client.WriteByte(42)
            $PID
        } finally {
            $client.Dispose()
        }
    }
    $null = $pipe.WaitForConnectionAsync($deadline.Token).GetAwaiter().GetResult()
    $data = [byte[]]::new(1)
    $count = $pipe.ReadAsync($data, 0, 1, $deadline.Token).GetAwaiter().GetResult()
    if (-not (Wait-Job -Job $job -Timeout 5)) { throw 'Client did not finish' }
    $childPid = Receive-Job -Job $job
    if (-not $childPid -or $childPid -eq $PID -or $count -ne 1 -or $data[0] -ne 42) {
        throw 'Expected a marker from a separate background process'
    }
    'CurrentUserOnly: same-user background process connected; marker received'
} finally {
    $pipe.Dispose()
    $deadline.Dispose()
    if ($job) { Remove-Job -Job $job -Force }
}
