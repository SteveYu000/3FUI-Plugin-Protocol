//! 0.4 示例共享的传输代码和 ab-av1.sample/1 数据绑定。
use serde::Deserialize;
use serde_json::{json, Value};
use std::io::{self, BufRead, Read, Write};

pub mod interactive;
pub const QUALITY: &str = "video.quality.value";
pub const MODE: &str = "video.quality.mode";
pub const RATE: &str = "video.quality.rate";
pub const PROVIDER: &str = "ab-av1.sample/1";
pub const OPEN: &str = "openSample";
pub const APPLY: &str = "applySample";
pub const CHANGED: &str = "parameters.changed";
const LIMIT: usize = 1024 * 1024;

#[derive(Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Grants {
    pub read_fields: Vec<String>,
    pub review_jobs: Vec<String>,
    // 实测空权限可能不出现在握手中。缺少的权限绝不视作已授权。
    #[serde(default)]
    pub write_fields: Vec<String>,
    #[serde(default)]
    pub events: Vec<String>,
    #[serde(default)]
    pub update_actions: Vec<String>,
}
pub fn has(list: &[String], item: &str) -> bool {
    list.iter().any(|v| v == item)
}
pub fn grants(p: &Value) -> Option<Grants> {
    if p["protocol"] != "0.4" {
        return None;
    }
    let g: Grants = serde_json::from_value(p["grants"].clone()).ok()?;
    if !has(&g.review_jobs, PROVIDER)
        || ![MODE, RATE, QUALITY].iter().all(|k| has(&g.read_fields, k))
    {
        return None;
    }
    Some(g)
}

pub fn success(id: &Value, data: Value) -> Value {
    json!({"id":id,"result":data})
}
pub fn reject(id: &Value, code: i64, why: &str) -> Value {
    json!({"id":id,"error":{"code":code,"message":why}})
}
pub fn hello(id: &Value, actions: &[&str]) -> Value {
    success(
        id,
        json!({"protocol":"0.4","actions":actions,"implementation":{"name":"Rust","pid":std::process::id()}}),
    )
}

// 与 0.4 服务保持一致。只允许 ASCII 数字，整数部分 1 到 5 位，可选小数部分 1 到 6 位。
fn parse_quality(text: &str) -> Option<f64> {
    fn digits(part: &str, max: usize) -> bool {
        (1..=max).contains(&part.len()) && part.bytes().all(|b| b.is_ascii_digit())
    }
    let valid = match text.split_once('.') {
        Some((whole, fraction)) => digits(whole, 5) && digits(fraction, 6),
        None => digits(text, 5),
    };
    if valid {
        text.parse().ok()
    } else {
        None
    }
}

// 唯一输入来源是这一次 action/invoke。回填后不要从控件重新构造快照。
pub fn preview(id: &Value, p: &Value) -> Value {
    let metric = &p["values"]["metric"]; // 清单字段叫 criterion，传入的参数名叫 metric。
    let crf = p["fields"][QUALITY].as_str().and_then(parse_quality);
    let Some(number) = crf else {
        return reject(id, -32602, "质量值必须是十进制文本");
    };
    if p["fields"][MODE] != "crf"
        || p["fields"][RATE] != "crf"
        || !matches!(metric.as_str(), Some("vmaf" | "xpsnr"))
        || !p["snapshotId"].is_string()
    {
        return reject(id, -32602, "快照或指标无效");
    }
    success(
        id,
        json!({"intent":{"kind":"job.review","provider":PROVIDER,
        "snapshotId":p["snapshotId"],"args":{"metric":metric,"crf":number}}}),
    )
}

// 独立进程只在 stdout 输出消息。读到 exit 或 EOF 时释放局部状态并退出。
pub fn serve(mut handle: impl FnMut(&Value) -> Vec<Value>) -> io::Result<()> {
    let mut reader = io::stdin().lock();
    let mut writer = io::stdout().lock();
    let mut data = Vec::new();
    loop {
        data.clear();
        let size = (&mut reader)
            .take(LIMIT as u64 + 1)
            .read_until(b'\n', &mut data)?;
        if size == 0 {
            break;
        }
        if size > LIMIT || data.last() != Some(&b'\n') {
            return Err(io::ErrorKind::InvalidData.into());
        }
        let input: Value = serde_json::from_slice(&data)?;
        if input["jsonrpc"] != "2.0" {
            return Err(io::ErrorKind::InvalidData.into());
        }
        if input["method"] == "exit" {
            break;
        }
        for mut msg in handle(&input) {
            msg["jsonrpc"] = json!("2.0");
            let raw = serde_json::to_vec(&msg)?;
            if raw.len() >= LIMIT {
                return Err(io::ErrorKind::InvalidData.into());
            }
            writer.write_all(&raw)?;
            writer.write_all(b"\n")?;
            writer.flush()?;
        }
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::parse_quality;

    #[test]
    fn quality_syntax() {
        for (raw, value) in [
            ("0", 0.0),
            ("00028", 28.0),
            ("28.000000", 28.0),
            ("64", 64.0),
            ("99999.999999", 99999.999999),
        ] {
            assert_eq!(parse_quality(raw), Some(value), "{raw:?}");
        }
        for bad in [
            "",
            "-5",
            "+28",
            "1e2",
            "28.",
            "28.0000000",
            "000028",
            "100000",
            "24,5",
            "28\n",
            " 28",
            ".5",
            "２８",
        ] {
            assert!(parse_quality(bad).is_none(), "{bad:?}");
        }
    }
}
