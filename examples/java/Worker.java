package demo;

import com.google.gson.*;
import java.math.BigDecimal;
import java.util.regex.Pattern;

// 编译成 sample.jar。运行器创建一个 Worker，并分派原始 JSON 字符串。
public final class Worker implements AutoCloseable {
    static final String QUALITY = "video.quality.value";
    static final String PROVIDER = "ab-av1.sample/1";
    private static final Pattern DECIMAL = Pattern.compile("[0-9]{1,5}([.][0-9]{1,6})?");
    private boolean ready;

    static boolean has(JsonObject grants, String key, String value) {
        return grants.has(key) && grants.getAsJsonArray(key).contains(new JsonPrimitive(value));
    }

    static String[] fail(JsonObject reply, int code, String text) {
        JsonObject error = new JsonObject();
        error.addProperty("code", code);
        error.addProperty("message", text);
        reply.add("error", error);
        return new String[]{reply.toString()};
    }

    public String[] receive(String line) {
        JsonObject frame = JsonParser.parseString(line).getAsJsonObject();
        if (!frame.has("method") || !frame.has("id")) return new String[0];
        JsonObject reply = new JsonObject();
        reply.addProperty("jsonrpc", "2.0");
        reply.add("id", frame.get("id"));
        JsonObject p = frame.getAsJsonObject("params");
        JsonObject data = new JsonObject();
        switch (frame.get("method").getAsString()) {
            case "initialize" -> {
                JsonObject g = p.getAsJsonObject("grants");
                if (ready || !p.get("protocol").getAsString().equals("0.4")
                    || !has(g, "reviewJobs", PROVIDER) || !has(g,"readFields",QUALITY)
                    || !has(g, "readFields", "video.quality.mode")
                    || !has(g, "readFields", "video.quality.rate")) {
                    return fail(reply, -32003, "incompatible grants");
                }
                ready = true;
                JsonArray actions = new JsonArray();
                actions.add("openSample");
                data.add("actions", actions);
                data.addProperty("protocol", "0.4");
                JsonObject info = new JsonObject();
                info.addProperty("name", "Java");
                info.addProperty("pid", ProcessHandle.current().pid());
                data.add("implementation", info);
            }
            case "action/invoke" -> {
                JsonObject fields = p.getAsJsonObject("fields");
                String metric = p.getAsJsonObject("values").get("metric").getAsString();
                if (!ready || !p.get("action").getAsString().equals("openSample")
                    || !fields.get("video.quality.mode").getAsString().equals("crf")
                    || !fields.get("video.quality.rate").getAsString().equals("crf")
                    || !(metric.equals("vmaf") || metric.equals("xpsnr"))) {
                    return fail(reply,-32602,"invalid preview");
                }
                JsonObject inputs = new JsonObject();
                inputs.addProperty("metric",metric);
                JsonElement token = fields.get(QUALITY);
                if (token == null || !token.isJsonPrimitive() || !token.getAsJsonPrimitive().isString()
                    || !DECIMAL.matcher(token.getAsString()).matches()) {
                    return fail(reply, -32602, "invalid CRF");
                }
                inputs.addProperty("crf", new BigDecimal(token.getAsString()));
                JsonObject result = new JsonObject();
                result.addProperty("kind","job.review");
                result.addProperty("provider",PROVIDER);
                result.add("snapshotId",p.get("snapshotId"));
                result.add("args",inputs);
                data.add("intent",result);
            }
            case "shutdown" -> { close(); data = null; }
            default -> { return fail(reply,-32601,"unknown method"); }
        }
        reply.add("result",data);
        return new String[]{reply.toString()};
    }

    @Override public void close() { ready = false; }
}
