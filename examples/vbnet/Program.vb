Option Strict On
Imports System.Globalization
Imports System.Text
Imports System.Text.Json.Nodes
Imports System.Text.RegularExpressions

' 独立进程和 .NET 模块共用相同的消息处理方法。
Public NotInheritable Class Worker
    Implements IDisposable
    Private Const Quality As String = "video.quality.value"
    Private Const Provider As String = "ab-av1.sample/1"
    ' 不将 JSON 数字悄悄转成文本。先检查协议语法，再按固定小数点解析。
    Private Shared ReadOnly QualityText As New Regex("\A[0-9]{1,5}([.][0-9]{1,6})?\z",
        RegexOptions.CultureInvariant Or RegexOptions.NonBacktracking)
    Private ready As Boolean

    Private Shared Function Has(items As JsonNode, required As String) As Boolean
        If items Is Nothing Then Return False
        For Each item In items.AsArray()
            If item.ToString() = required Then Return True
        Next
        Return False
    End Function

    Public Function Receive(line As String) As String()
        Dim frame = JsonNode.Parse(line).AsObject()
        Dim method As String = frame("method")?.ToString()
        If method = "exit" OrElse frame("id") Is Nothing OrElse method Is Nothing Then Return {}
        Dim p = frame("params")
        Dim reply As New JsonObject From {{"jsonrpc", "2.0"}, {"id", frame("id").DeepClone()}}
        Dim fail As Action(Of Integer, String) =
            Sub(code, text)
                reply("error") = New JsonObject From {{"code", code}, {"message", text}}
            End Sub
        Select Case method
            Case "initialize"
                Dim g = p("grants")
                If ready OrElse p("protocol").ToString() <> "0.4" OrElse
                   Not Has(g("reviewJobs"), Provider) OrElse Not Has(g("readFields"), Quality) OrElse
                   Not Has(g("readFields"), "video.quality.mode") OrElse Not Has(g("readFields"), "video.quality.rate") Then
                    fail(-32003, "incompatible grants")
                Else
                    ready = True
                    Dim actions As New JsonArray()
                    actions.Add(JsonValue.Create("openSample"))
                    reply("result") = New JsonObject From {
                        {"protocol", "0.4"}, {"actions", actions},
                        {"implementation", New JsonObject From {{"name", "VB.NET"}, {"pid", Environment.ProcessId}}}
                    }
                End If
            Case "action/invoke"
                Dim fields = p("fields")
                Dim metric As String = p("values")("metric")?.ToString()
                Dim value As Decimal
                Dim token = TryCast(fields(Quality), JsonValue)
                Dim raw As String = Nothing
                If Not ready OrElse p("action")?.ToString() <> "openSample" OrElse
                   fields("video.quality.mode")?.ToString() <> "crf" OrElse fields("video.quality.rate")?.ToString() <> "crf" OrElse
                   (metric <> "vmaf" AndAlso metric <> "xpsnr") OrElse
                   token Is Nothing OrElse Not token.TryGetValue(Of String)(raw) OrElse
                   Not QualityText.IsMatch(raw) OrElse
                   Not Decimal.TryParse(raw, NumberStyles.AllowDecimalPoint, CultureInfo.InvariantCulture, value) Then
                    fail(-32602, "invalid preview")
                Else
                    Dim inputs As New JsonObject From {{"metric", metric}, {"crf", value}}
                    Dim intent As New JsonObject From {
                        {"kind", "job.review"}, {"provider", Provider},
                        {"snapshotId", p("snapshotId").DeepClone()}, {"args", inputs}
                    }
                    reply("result") = New JsonObject From {{"intent", intent}}
                End If
            Case "shutdown"
                Dispose()
                reply("result") = Nothing
            Case Else
                fail(-32601, "unknown method")
        End Select
        Return {reply.ToJsonString()}
    End Function
    Public Sub Dispose() Implements IDisposable.Dispose
        ready = False
    End Sub
End Class

Module Entry
    Public Sub Main()
        Console.InputEncoding = New UTF8Encoding(False)
        Console.OutputEncoding = New UTF8Encoding(False)
        Using worker As New Worker()
            While True
                Dim line = Console.ReadLine()
                If line Is Nothing OrElse Encoding.UTF8.GetByteCount(line) >= 1048576 Then Exit While
                If JsonNode.Parse(line)("method")?.ToString() = "exit" Then Exit While
                For Each msg In worker.Receive(line)
                    Console.WriteLine(msg)
                    Console.Out.Flush()
                Next
            End While
        End Using
    End Sub
End Module
