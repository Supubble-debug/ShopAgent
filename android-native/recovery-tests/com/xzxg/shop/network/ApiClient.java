package com.xzxg.shop.network;

import org.json.JSONArray;
import org.json.JSONObject;
import java.util.ArrayList;
import java.util.List;

/** Network boundary double; tests compile the actual AgentStreamController. */
public final class ApiClient {
    public interface SseCallback { void onEvent(JSONObject event); void onError(Throwable error); }
    public static final class StreamCall { public boolean canceled; public void cancel() { canceled = true; } }
    public static final class ApiException extends RuntimeException {
        public final int statusCode;
        public ApiException(int code) { super("HTTP " + code); statusCode = code; }
    }
    public final List<SseCallback> callbacks = new ArrayList<>();
    public int sends, subscriptions;
    public volatile int cancellations;
    public long afterSeq;
    public String messageId;
    public JSONObject createSession(String title) { return new JSONObject().put("session_id", "server"); }
    public StreamCall streamMessage(String session, String id, String text, JSONArray files, SseCallback callback) {
        sends++; messageId = id; callbacks.add(callback); return new StreamCall();
    }
    public StreamCall subscribeAgentRun(String run, long after, SseCallback callback) {
        subscriptions++; afterSeq = after; callbacks.add(callback); return new StreamCall();
    }
    public void cancelAgentRun(String run) { cancellations++; }
    public JSONObject cancelAgentMessage(String session, String id, String text, JSONArray files) {
        cancellations++; return new JSONObject().put("run_id", "run").put("status", "canceled");
    }
    public SseCallback latest() { return callbacks.get(callbacks.size() - 1); }
}
