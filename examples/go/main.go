// 单次预览。只使用标准库，无宿主 SDK。
package main

import (
	"bufio"
	"encoding/json"
	"os"
	"regexp"
	"strconv"
)

type object = map[string]any

const quality = "video.quality.value"
const provider = "ab-av1.sample/1"

// 与宿主一致。整数部分可含前导零，不允许正负号、科学计数法或尾随小数点。
var decimalText = regexp.MustCompile("^[0-9]{1,5}([.][0-9]{1,6})?$")

func dict(v any) object { a, _ := v.(object); return a }
func has(v any, k string) bool {
	list, _ := v.([]any)
	for _, value := range list {
		if value == k {
			return true
		}
	}
	return false
}
func main() {
	input := bufio.NewScanner(os.Stdin)
	input.Buffer(make([]byte, 4096), 1<<20)
	send := json.NewEncoder(os.Stdout)
	ready := false
	for input.Scan() {
		var frame object
		if json.Unmarshal(input.Bytes(), &frame) != nil || frame["jsonrpc"] != "2.0" {
			return
		}
		if frame["method"] == "exit" {
			return
		}
		if frame["id"] == nil || frame["method"] == nil {
			continue
		}
		result := object{"jsonrpc": "2.0", "id": frame["id"]}
		fail := func(code int, text string) { result["error"] = object{"code": code, "message": text} }
		p := dict(frame["params"])
		switch frame["method"] {
		case "initialize":
			g := dict(p["grants"])
			if ready || p["protocol"] != "0.4" || !has(g["reviewJobs"], provider) || !has(g["readFields"], quality) || !has(g["readFields"], "video.quality.mode") || !has(g["readFields"], "video.quality.rate") {
				fail(-32003, "incompatible grants")
				break
			}
			ready = true
			result["result"] = object{"protocol": "0.4", "actions": []string{"openSample"}, "implementation": object{"name": "Go", "pid": os.Getpid()}}
		case "action/invoke":
			fields := dict(p["fields"])
			raw, _ := fields[quality].(string)
			if !decimalText.MatchString(raw) {
				fail(-32602, "invalid CRF")
				break
			}
			number, e := strconv.ParseFloat(raw, 64)
			metric := dict(p["values"])["metric"]
			if !ready || p["action"] != "openSample" || fields["video.quality.mode"] != "crf" || fields["video.quality.rate"] != "crf" ||
				e != nil || (metric != "vmaf" && metric != "xpsnr") || p["snapshotId"] == nil {
				fail(-32602, "invalid preview")
				break
			}
			result["result"] = object{"intent": object{"kind": "job.review", "provider": provider, "snapshotId": p["snapshotId"], "args": object{"metric": metric, "crf": number}}}
		case "shutdown":
			ready = false
			result["result"] = nil
		default:
			fail(-32601, "unknown method")
		}
		if send.Encode(result) != nil {
			return
		}
	}
}
