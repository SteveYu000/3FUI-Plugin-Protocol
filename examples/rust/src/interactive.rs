//! 只读常驻版和回填版共用状态机。等待回调时继续读取标准输入。
use super::*;

enum State {
    New,
    Subscribing(Value),
    Ready,
    Reading { token: String, click: Value },
    Writing { token: String, click: Value },
    Closing,
}

struct Plugin {
    write_enabled: bool,
    state: State,
    invocations: u64,
    completed: u64,
}
fn ui(surface: &Value, title: &str, enabled: bool) -> Value {
    json!({"method":"ui/update","params":{
        "surfaceId":surface,"id":OPEN,"properties":{"text":title,"enabled":enabled}
    }})
}
fn callback_failure(click: &Value, response: &Value) -> Vec<Value> {
    let e = &response["error"];
    let code = e["code"].as_i64().unwrap_or(-32000);
    let why = e["message"].as_str().unwrap_or("回调失败，请刷新后检查");
    vec![
        ui(&click["params"]["surfaceId"], "样本编码", true),
        reject(&click["id"], code, why),
    ]
}
impl Plugin {
    fn begin(&mut self, m: &Value) -> Vec<Value> {
        let id = &m["id"];
        let ok = grants(&m["params"]).is_some_and(|g| {
            has(&g.events, CHANGED)
                && has(&g.update_actions, OPEN)
                && (!self.write_enabled || has(&g.write_fields, QUALITY))
        });
        if !matches!(self.state, State::New) || !ok {
            return vec![reject(id, -32003, "授权或会话不匹配")];
        }
        self.state = State::Subscribing(id.clone());
        vec![json!({"id":"sub","method":"events/subscribe","params":{"events":[CHANGED]}})]
    }

    fn invoke(&mut self, m: &Value) -> Vec<Value> {
        let id = &m["id"];
        let p = &m["params"];
        if !matches!(self.state, State::Ready) {
            return vec![reject(id, -32006, "有未完成的请求")];
        }
        if p["action"] != OPEN && !(self.write_enabled && p["action"] == APPLY) {
            return vec![reject(id, -32003, "未声明的动作")];
        }
        if !p["revision"].is_u64()
            || !p["surfaceId"].is_string()
            || !p["fields"][QUALITY].is_string()
        {
            return vec![reject(id, -32602, "缺少快照")];
        }
        let checked = preview(id, p);
        if checked.get("error").is_some() {
            return vec![checked];
        }
        self.invocations += 1;
        let token = format!("read-{}", self.invocations);
        self.state = State::Reading {
            token: token.clone(),
            click: m.clone(),
        };
        vec![
            ui(&p["surfaceId"], "读取参数…", false),
            json!({"id":token,
            "method":"parameters/get","params":{"surfaceId":p["surfaceId"],"fields":[QUALITY]}}),
        ]
    }

    fn finish(&mut self, click: &Value) -> Vec<Value> {
        self.completed += 1;
        let p = &click["params"];
        // 这里的 p 仍是点击时的原快照。即使已写成 24.5，结果也必须保留原 CRF。
        vec![
            ui(
                &p["surfaceId"],
                &format!("样本编码 ({})", self.completed),
                true,
            ),
            preview(&click["id"], p),
        ]
    }

    fn response(&mut self, m: &Value) -> Vec<Value> {
        let id = &m["id"];
        let r = &m["result"];
        match std::mem::replace(&mut self.state, State::Ready) {
            State::Subscribing(first) if id == "sub" => {
                if !r["events"]
                    .as_array()
                    .is_some_and(|xs| xs.iter().any(|v| v == CHANGED))
                {
                    self.state = State::Closing;
                    return vec![reject(&first, -32003, "事件订阅失败")];
                }
                let actions = if self.write_enabled {
                    vec![OPEN, APPLY]
                } else {
                    vec![OPEN]
                };
                vec![hello(&first, &actions)]
            }
            State::Reading { token, click } if *id == token => {
                if m.get("error").is_some() {
                    return callback_failure(&click, m);
                }
                let p = &click["params"];
                if r["revision"] != p["revision"] || r["fields"][QUALITY] != p["fields"][QUALITY] {
                    return vec![
                        ui(&p["surfaceId"], "样本编码", true),
                        reject(&click["id"], -32009, "参数已变化，请重新点击"),
                    ];
                }
                if p["action"] == OPEN {
                    return self.finish(&click);
                }
                let token = format!("set-{}", self.invocations);
                let request = json!({"id":token,"method":"parameters/set","params":{
                    "surfaceId":p["surfaceId"],"expectedRevision":p["revision"],"values":{(QUALITY):"24.5"}}});
                self.state = State::Writing { token, click };
                vec![request]
            }
            State::Writing { token, click } if *id == token => {
                if m.get("error").is_some() || !r["revision"].is_u64() {
                    return callback_failure(&click, m);
                }
                // 同值写入允许 revision 不变。这里不再次发送写请求。
                self.finish(&click)
            }
            pending => {
                self.state = pending;
                vec![]
            }
        }
    }

    fn shutdown(&mut self, id: &Value) -> Vec<Value> {
        // 0.4 通常先等动作完成。提前停止时先结束宿主请求，放弃未答回调。
        // 从此保持 Closing，迟到的 get/set 结果不能触发预览或第二次写入。
        let mut replies = Vec::new();
        match std::mem::replace(&mut self.state, State::Closing) {
            State::Reading { click, .. } => {
                replies.push(reject(&click["id"], -32000, "插件停止，已取消读取"));
            }
            State::Writing { click, .. } => {
                replies.push(reject(
                    &click["id"],
                    -32000,
                    "插件停止，写入结果未知，请重新读取",
                ));
            }
            State::Subscribing(first) => {
                replies.push(reject(&first, -32000, "插件停止，已取消握手"));
            }
            _ => {}
        }
        // 示例没有子进程。实际插件须在回复前完成资源清理。
        replies.push(success(id, Value::Null));
        replies
    }

    fn handle(&mut self, m: &Value) -> Vec<Value> {
        let id = &m["id"];
        let p = &m["params"];
        match m["method"].as_str() {
            Some("initialize") if !id.is_null() => self.begin(m),
            Some("shutdown") if !id.is_null() => self.shutdown(id),
            _ if matches!(self.state, State::Closing) => vec![],
            Some(CHANGED) if matches!(self.state, State::Ready) => {
                let raw = p["fields"][QUALITY].as_str().unwrap_or_default();
                let title = if raw.is_empty()
                    || raw.chars().any(char::is_control)
                    || raw.chars().count() > 16
                {
                    "样本编码".to_string()
                } else {
                    format!("样本编码 · {raw}")
                };
                let mut edit = ui(&p["surfaceId"], &title, true);
                edit["params"]["expectedRevision"] = p["revision"].clone();
                vec![edit]
            }
            Some("action/invoke") if !id.is_null() => self.invoke(m),
            None if !id.is_null() => self.response(m),
            _ if !id.is_null() => vec![reject(id, -32601, "未知请求")],
            _ => vec![],
        }
    }
}
pub fn run(write_enabled: bool) -> std::io::Result<()> {
    let mut state = Plugin {
        write_enabled,
        state: State::New,
        invocations: 0,
        completed: 0,
    };
    serve(|m| state.handle(m))
}
