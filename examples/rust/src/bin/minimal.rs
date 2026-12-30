//! 最小只读版。只使用点击消息中的快照，不订阅、不回调、不写入。
use serde_json::Value;
use threefui_quality::{grants, hello, preview, reject, serve, success, OPEN};

fn main() -> std::io::Result<()> {
    let mut ready = false;
    serve(|m| {
        let id = &m["id"];
        let p = &m["params"];
        if id.is_null() {
            return vec![];
        } // exit 由 serve 统一处理
        let answer = match m["method"].as_str() {
            Some("initialize") if !ready && grants(p).is_some() => {
                ready = true;
                hello(id, &[OPEN])
            }
            Some("initialize") => reject(id, -32003, "协议、权限或握手顺序不符"),
            Some("action/invoke") if ready && p["action"] == OPEN => preview(id, p),
            Some("action/invoke") => reject(id, -32003, "动作未启用"),
            Some("shutdown") => {
                ready = false;
                success(id, Value::Null)
            }
            Some(_) => reject(id, -32601, "未知请求"),
            None => return vec![],
        };
        vec![answer]
    })
}
