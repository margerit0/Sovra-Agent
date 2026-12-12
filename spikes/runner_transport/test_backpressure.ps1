#requires -Version 7.2
using namespace System.Net
using namespace System.Net.Sockets
using namespace System.Net.WebSockets
using namespace System.Threading

# ADR 003。仅使用回环上的 WebSocket 消息帧，不执行 HTTP 升级、TLS 或真实工单。
$ErrorActionPreference = 'Stop'

function New-SovraLoopbackPair($token) {
    $listener = [TcpListener]::new([IPAddress]::Loopback, 0)
    $client = [TcpClient]::new([AddressFamily]::InterNetwork)
    $peer = $null
    try {
        $listener.Start()
        $port = $listener.LocalEndpoint.Port
        $null = $client.ConnectAsync([IPAddress]::Loopback, $port, $token).GetAwaiter().GetResult()
        $peer = $listener.AcceptTcpClientAsync($token).GetAwaiter().GetResult()
        # 两端都可能发送正文。限制缓冲，仍须逐轮确认发送任务确实未完成。
        foreach ($socket in $client, $peer) {
            $socket.SendBufferSize = 0
            $socket.ReceiveBufferSize = 64KB
        }
        $interval = [Timeout]::InfiniteTimeSpan
        return @{
            Runner = [WebSocket]::CreateFromStream($client.GetStream(), $false, 'trial', $interval)
            Engine = [WebSocket]::CreateFromStream($peer.GetStream(), $true, 'trial', $interval)
            Client = $client
            Peer = $peer
        }
    } catch {
        $client.Dispose()
        if ($peer) { $peer.Dispose() }
        throw
    } finally {
        $listener.Stop()
    }
}

function Send-SovraMarker($sender, $receiver, [string]$marker, $token) {
    $bytes = [Text.Encoding]::UTF8.GetBytes($marker)
    $frame = [ArraySegment[byte]]::new($bytes)
    $send = $sender.SendAsync($frame, [WebSocketMessageType]::Text, $true, $token)
    $buffer = [ArraySegment[byte]]::new([byte[]]::new(128))
    $text = ''
    do {
        $part = $receiver.ReceiveAsync($buffer, $token).GetAwaiter().GetResult()
        if ($part.MessageType -ne [WebSocketMessageType]::Text) { throw 'Expected text' }
        $text += [Text.Encoding]::UTF8.GetString($buffer.Array, 0, $part.Count)
    } until ($part.EndOfMessage)
    $null = $send.GetAwaiter().GetResult()
    if ($text -cne $marker) { throw "Unexpected marker: $text" }
}

function Test-SovraControlPath([bool]$separate, [string]$direction, [int]$messageBytes) {
    $pairs = @()
    $deadline = [CancellationTokenSource]::new([TimeSpan]::FromSeconds(10))
    $token = $deadline.Token
    try {
        $pairs += New-SovraLoopbackPair $token
        if ($separate) { $pairs += New-SovraLoopbackPair $token }
        $bulk = $pairs[0]
        $control = $pairs[-1]
        $upload = $direction -eq 'upload'
        $sender, $receiver = $bulk.Runner, $bulk.Engine
        if (-not $upload) { $sender, $receiver = $receiver, $sender }

        # 接收端暂不读正文。每块都是完整消息，并非一条消息的分片。
        $data = [ArraySegment[byte]]::new([byte[]]::new($messageBytes))
        $count = 0
        do {
            $pending = $sender.SendAsync($data, [WebSocketMessageType]::Binary, $true, $token)
            $count++
            if (-not $pending.Wait(100, $token)) { break }
        } while ($count * $messageBytes -lt 4MB)
        if ($pending.IsCompleted) { throw 'No pending write. Backpressure not reproduced.' }

        # 每个方向只允许一个写者。共用连接上传时可先送达停止，但不能并发写回执；
        # 下载时 Engine 自己的写者正忙，连停止也要等。独立连接则先完成往返。
        if ($separate -or $upload) {
            Send-SovraMarker $control.Engine $control.Runner 'stop_assignment' $token
        }
        if ($separate) {
            Send-SovraMarker $control.Runner $control.Engine 'received' $token
        }
        if ($pending.IsCompleted) { throw 'Bulk write no longer blocked' }

        # 只排空已经开始发送的消息，核对每条边界和字节数。
        $buffer = [ArraySegment[byte]]::new([byte[]]::new(64KB))
        for ($i = 0; $i -lt $count; $i++) {
            $size = 0
            do {
                $part = $receiver.ReceiveAsync($buffer, $token).GetAwaiter().GetResult()
                if ($part.MessageType -ne [WebSocketMessageType]::Binary) { throw 'Expected binary' }
                $size += $part.Count
            } until ($part.EndOfMessage)
            if ($size -ne $messageBytes) { throw "Incomplete message: $size" }
        }
        $null = $pending.GetAwaiter().GetResult()
        if (-not $separate) {
            if (-not $upload) {
                Send-SovraMarker $control.Engine $control.Runner 'stop_assignment' $token
            }
            Send-SovraMarker $control.Runner $control.Engine 'received' $token
        }
        $token.ThrowIfCancellationRequested()
        return $count
    } finally {
        foreach ($pair in $pairs) {
            foreach ($resource in $pair.Values) { $resource.Dispose() }
        }
        $deadline.Dispose()
    }
}

foreach ($bytes in 4MB, 64KB) {
    foreach ($direction in 'upload', 'download') {
        foreach ($separate in $false, $true) {
            $counts = foreach ($trial in 1..10) { Test-SovraControlPath $separate $direction $bytes }
            $range = $counts | Measure-Object -Minimum -Maximum
            Write-Output "$direction $($bytes / 1KB) KiB, separate=$separate, messages=$($range.Minimum)..$($range.Maximum), 10 trials OK"
        }
    }
}
