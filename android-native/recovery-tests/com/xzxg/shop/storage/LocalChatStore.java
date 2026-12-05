package com.xzxg.shop.storage;

import org.json.JSONArray;
import org.json.JSONObject;

/** Simulates atomic preference commits and storage failure without Android. */
public final class LocalChatStore {
    public JSONObject pending;
    public long rejectSeq = -1;
    public String prepareOutgoingMessage(String local, String text, JSONArray files) {
        if (pending == null) pending = new JSONObject().put("client_message_id", "stable").put("content", text).put("attachments", files);
        return pending.getString("client_message_id");
    }
    public JSONObject pendingOutgoingMessage(String local) { return pending == null ? null : new JSONObject(pending.toString()); }
    public void bindServerSession(String local, String server) {}
    public void checkpointOutgoingEvent(String local, String id, JSONObject event) {
        if (event.optLong("seq") == rejectSeq) throw new IllegalStateException("storage full");
        JSONArray journal = pending.optJSONArray("events");
        if (journal == null || "snapshot".equals(event.optString("type"))) journal = new JSONArray();
        journal.put(event);
        pending.put("events", journal).put("run_id", event.optString("run_id")).put("last_seq", event.optLong("seq"));
    }
    public void completeOutgoingMessage(String local, String id) { pending = null; }
    public void cancelOutgoingMessage(String local, String id) { if (pending != null) pending.put("canceled", true); }
}
