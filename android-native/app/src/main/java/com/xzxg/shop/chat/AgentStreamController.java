package com.xzxg.shop.chat;

import com.xzxg.shop.network.ApiClient;
import com.xzxg.shop.storage.LocalChatStore;

import android.os.Handler;
import android.os.Looper;

import org.json.JSONArray;
import org.json.JSONObject;

import java.util.UUID;

public class AgentStreamController {
    public interface Listener {
        void onSessionSyncRequested(String localSessionId, String serverSessionId, String title, String summary);

        void onServerSessionCreated(String localSessionId, String serverSessionId);

        void onStreamStarting(String localSessionId, String serverSessionId, String title);

        void onEvent(String localSessionId, JSONObject event);

        void onAuthExpired();

        void onCreateSessionFailed(String message, Throwable error);

        void onStreamFailed(String message, Throwable error);
    }

    private volatile boolean streaming;
    private volatile boolean stopRequested;
    private volatile String activeRunId = "";
    private volatile ApiClient.StreamCall activeStreamCall;
    private volatile String activeLocalSessionId = "";
    private volatile String activeServerSessionId = "";
    private volatile String activeTitle = "";
    private volatile String activeRequestId = "";
    private volatile String activeClientMessageId = "";
    private LocalChatStore activeChatStore;
    private JSONObject activeMessage;
    private int connectionGeneration;
    private int retries;
    private RunEventCursor cursor = new RunEventCursor();
    private final Handler mainHandler = new Handler(Looper.getMainLooper());

    public boolean isStreaming() {
        return streaming;
    }

    public boolean isStopRequested() {
        return stopRequested;
    }

    public String activeRunId() {
        return activeRunId == null ? "" : activeRunId;
    }

    public String activeLocalSessionId() {
        return activeLocalSessionId == null ? "" : activeLocalSessionId;
    }

    public String activeServerSessionId() {
        return activeServerSessionId == null ? "" : activeServerSessionId;
    }

    public String activeTitle() {
        return activeTitle == null ? "" : activeTitle;
    }

    public String activeRequestId() {
        return activeRequestId == null ? "" : activeRequestId;
    }

    public String activeClientMessageId() { return activeClientMessageId; }

    public String begin(String localSessionId) {
        cancelActiveCall();
        connectionGeneration++;
        retries = 0;
        cursor = new RunEventCursor();
        streaming = true;
        stopRequested = false;
        activeRunId = "";
        activeLocalSessionId = localSessionId == null ? "" : localSessionId;
        activeRequestId = UUID.randomUUID().toString();
        return activeRequestId;
    }

    public void start(ApiClient api, LocalChatStore chatStore, String localSessionId, String serverSessionId, String text, JSONArray attachments, Listener listener) {
        String ownerLocalSessionId = safe(localSessionId);
        String ownerServerSessionId = safe(serverSessionId);
        String title = titleFromText(text);
        final String clientMessageId;
        try {
            clientMessageId = chatStore.prepareOutgoingMessage(ownerLocalSessionId, text, attachments);
        } catch (Exception error) {
            if (listener != null) listener.onStreamFailed(readableErrorMessage(error), error);
            return;
        }
        String requestId = begin(ownerLocalSessionId);
        activeClientMessageId = clientMessageId;
        activeChatStore = chatStore;
        activeMessage = chatStore.pendingOutgoingMessage(ownerLocalSessionId);
        if (!ownerServerSessionId.isEmpty()) {
            if (listener != null) {
                listener.onSessionSyncRequested(ownerLocalSessionId, ownerServerSessionId, title, text);
            }
            startStreamOnMain(api, chatStore, clientMessageId, requestId, ownerLocalSessionId, ownerServerSessionId, title, text, attachments, listener);
            return;
        }
        new Thread(() -> {
            try {
                JSONObject session = api.createSession("Android 新聊天");
                String createdServerSessionId = session.optString("session_id", "");
                if (createdServerSessionId.trim().isEmpty()) {
                    throw new IllegalStateException("创建会话失败：后端未返回 session_id");
                }
                if (!isCurrentRequest(requestId, ownerLocalSessionId)) {
                    return;
                }
                chatStore.bindServerSession(ownerLocalSessionId, createdServerSessionId);
                mainHandler.post(() -> {
                    if (!isCurrentRequest(requestId, ownerLocalSessionId)) {
                        return;
                    }
                    if (listener != null) {
                        listener.onSessionSyncRequested(ownerLocalSessionId, createdServerSessionId, title, text);
                        listener.onServerSessionCreated(ownerLocalSessionId, createdServerSessionId);
                    }
                    startStream(api, chatStore, clientMessageId, requestId, ownerLocalSessionId, createdServerSessionId, title, text, attachments, listener);
                });
            } catch (Exception error) {
                mainHandler.post(() -> {
                    if (!isCurrentRequest(requestId, ownerLocalSessionId)) {
                        return;
                    }
                    if (isAuthExpired(error)) {
                        stopStreamingOnly();
                        if (listener != null) {
                            listener.onAuthExpired();
                        }
                    } else if (listener != null) {
                        listener.onCreateSessionFailed("创建会话失败：" + readableErrorMessage(error), error);
                    }
                });
            }
        }).start();
    }

    public void prepareStream(String localSessionId, String serverSessionId, String title) {
        activeLocalSessionId = localSessionId == null ? "" : localSessionId;
        activeServerSessionId = serverSessionId == null ? "" : serverSessionId;
        activeTitle = title == null ? "" : title;
    }

    public void attachCall(ApiClient.StreamCall call) {
        activeStreamCall = call;
    }

    public void markRun(String runId) {
        activeRunId = runId == null ? "" : runId;
    }

    public boolean shouldIgnoreEvent(String ownerLocalSessionId, String currentLocalSessionId) {
        return stopRequested || !safe(ownerLocalSessionId).equals(safe(currentLocalSessionId));
    }

    public String ownerLocalOr(String fallbackLocalSessionId) {
        return activeLocalSessionId == null || activeLocalSessionId.isEmpty() ? safe(fallbackLocalSessionId) : activeLocalSessionId;
    }

    public boolean requestStop(ApiClient api) {
        if (!streaming) {
            return false;
        }
        stopRequested = true;
        connectionGeneration++;
        final String runId = activeRunId();
        final String sessionId = activeServerSessionId();
        final String localId = activeLocalSessionId();
        final String clientId = activeClientMessageId;
        final JSONObject record = activeMessage;
        final LocalChatStore storage = activeChatStore;
        try { if (storage != null) storage.cancelOutgoingMessage(localId, clientId); }
        catch (Exception ignored) { /* Keep the same identity even if local storage failed. */ }
        new Thread(() -> {
            // Cancellation is independent of closing the SSE connection. Resolve by
            // logical message when message_start itself was lost on the network.
            for (int attempt = 0; attempt < 4; attempt++) {
                try {
                    if (!sessionId.isEmpty() && record != null) {
                        api.cancelAgentMessage(sessionId, clientId, record.optString("content"), record.optJSONArray("attachments"));
                    } else if (!runId.isEmpty()) api.cancelAgentRun(runId);
                    if (storage != null) storage.completeOutgoingMessage(localId, clientId);
                    return;
                } catch (Exception error) {
                    try { Thread.sleep(Math.min(4000, 500L << attempt)); }
                    catch (InterruptedException interrupted) { return; }
                }
            }
        }).start();
        cancelActiveCall();
        return true;
    }

    public void cancelActiveCall() {
        connectionGeneration++;
        ApiClient.StreamCall call = activeStreamCall;
        if (call != null) {
            call.cancel();
        }
    }

    public void clearCall() {
        activeRunId = "";
        activeStreamCall = null;
    }

    public void reset() {
        cancelActiveCall();
        streaming = false;
        stopRequested = false;
        activeRunId = "";
        activeStreamCall = null;
        activeLocalSessionId = "";
        activeServerSessionId = "";
        activeTitle = "";
        activeRequestId = "";
        activeClientMessageId = "";
        activeMessage = null;
        activeChatStore = null;
    }

    public void stopStreamingOnly() {
        streaming = false;
    }

    private void startStreamOnMain(ApiClient api, LocalChatStore chatStore, String clientMessageId, String requestId, String localSessionId, String serverSessionId, String title, String text, JSONArray attachments, Listener listener) {
        mainHandler.post(() -> startStream(api, chatStore, clientMessageId, requestId, localSessionId, serverSessionId, title, text, attachments, listener));
    }

    private void startStream(ApiClient api, LocalChatStore chatStore, String clientMessageId, String requestId, String localSessionId, String serverSessionId, String title, String text, JSONArray attachments, Listener listener) {
        if (!isCurrentRequest(requestId, localSessionId)) {
            return;
        }
        prepareStream(localSessionId, serverSessionId, title);
        if (listener != null) {
            listener.onStreamStarting(localSessionId, serverSessionId, title);
        }
        JSONObject pending = chatStore.pendingOutgoingMessage(localSessionId);
        if (pending != null) {
            activeRunId = pending.optString("run_id");
            JSONArray journal = pending.optJSONArray("events");
            if (journal != null) {
                for (int i = 0; i < journal.length(); i++) {
                    JSONObject event = journal.optJSONObject(i);
                    if (event == null) continue;
                    if (listener != null) listener.onEvent(localSessionId, event);
                    cursor.applied(event.optLong("seq"));
                    String type = event.optString("type");
                    if ("message_end".equals(type) || ("snapshot".equals(type) && !"running".equals(event.optString("run_status")))) {
                        chatStore.completeOutgoingMessage(localSessionId, clientMessageId);
                        return;
                    }
                }
            }
            // User cancellation survives controller/activity recreation. A manual
            // /retry may confirm that cancellation but never resume generation.
            if (pending.optBoolean("canceled")) {
                new Thread(() -> {
                    try {
                        JSONObject canceled = api.cancelAgentMessage(serverSessionId, clientMessageId, text, attachments);
                        mainHandler.post(() -> {
                            if (!isCurrentRequest(requestId, localSessionId)) return;
                            activeRunId = canceled.optString("run_id");
                            connect(api, chatStore, clientMessageId, requestId, localSessionId, serverSessionId, text, attachments, listener);
                        });
                    } catch (Exception error) {
                        mainHandler.post(() -> { if (isCurrentRequest(requestId, localSessionId) && listener != null) listener.onStreamFailed("取消尚未确认，请稍后恢复原消息", error); });
                    }
                }).start();
                return;
            }
        }
        connect(api, chatStore, clientMessageId, requestId, localSessionId, serverSessionId, text, attachments, listener);
    }

    private void connect(ApiClient api, LocalChatStore chatStore, String clientMessageId, String requestId, String localSessionId, String serverSessionId, String text, JSONArray attachments, Listener listener) {
        if (!isCurrentRequest(requestId, localSessionId) || stopRequested) return;
        final int generation = ++connectionGeneration;
        ApiClient.SseCallback callback = new ApiClient.SseCallback() {
            private boolean current() { return generation == connectionGeneration && isCurrentRequest(requestId, localSessionId) && !stopRequested; }

            @Override public void onEvent(JSONObject event) {
                mainHandler.post(() -> {
                    if (!current()) return;
                    String type = event.optString("type");
                    String runId = event.optString("run_id");
                    if (!activeRunId.isEmpty() && !activeRunId.equals(runId)) return;
                    if (!runId.isEmpty()) activeRunId = runId;
                    long seq = event.optLong("seq");
                    boolean snapshot = "snapshot".equals(type);
                    RunEventCursor.Decision decision = event.has("seq") || snapshot ? cursor.inspect(seq, snapshot) : RunEventCursor.Decision.APPLY;
                    if (decision == RunEventCursor.Decision.DUPLICATE) return;
                    if (decision == RunEventCursor.Decision.GAP) {
                        reconnect(new IllegalStateException("回复序号缺口，正在补齐"));
                        return;
                    }
                    try {
                        if (listener != null) listener.onEvent(localSessionId, event);
                        chatStore.checkpointOutgoingEvent(localSessionId, clientMessageId, event);
                        cursor.applied(seq);
                        String status = event.optString("run_status");
                        if ("message_end".equals(type) || (snapshot && !"running".equals(status)) || ("duplicate_message".equals(type) && ("completed".equals(status) || "failed".equals(status) || "canceled".equals(status)))) {
                            chatStore.completeOutgoingMessage(localSessionId, clientMessageId);
                        }
                    } catch (Exception error) {
                        cancelActiveCall();
                        stopStreamingOnly();
                        if (listener != null) listener.onStreamFailed("本地恢复状态保存失败，请恢复原消息", error);
                    }
                });
            }

            @Override public void onError(Throwable error) {
                mainHandler.post(() -> { if (current()) reconnect(error); });
            }

            private void reconnect(Throwable error) {
                if (!current()) return;
                cancelActiveCall();
                if (isAuthExpired(error)) {
                    stopStreamingOnly();
                    if (listener != null) listener.onAuthExpired();
                    return;
                }
                boolean permanent = error instanceof ApiClient.ApiException && ((ApiClient.ApiException) error).statusCode >= 400 && ((ApiClient.ApiException) error).statusCode < 500 && ((ApiClient.ApiException) error).statusCode != 429;
                if (permanent || retries >= 8) {
                    if (listener != null) listener.onStreamFailed("恢复连接失败，原消息已保存，可稍后恢复：" + readableErrorMessage(error), error);
                    return;
                }
                long delay = Math.min(10000L, 500L << retries++);
                mainHandler.postDelayed(() -> {
                    if (isCurrentRequest(requestId, localSessionId) && !stopRequested) connect(api, chatStore, clientMessageId, requestId, localSessionId, serverSessionId, text, attachments, listener);
                }, delay);
            }
        };
        attachCall(activeRunId.isEmpty() ? api.streamMessage(serverSessionId, clientMessageId, text, attachments, callback) : api.subscribeAgentRun(activeRunId, cursor.lastSeq(), callback));
    }

    private boolean isCurrentRequest(String requestId, String localSessionId) {
        return streaming && !stopRequested && safe(requestId).equals(activeRequestId) && safe(localSessionId).equals(activeLocalSessionId);
    }

    private String titleFromText(String text) {
        String value = text == null ? "" : text.trim().replace('\n', ' ');
        if (value.isEmpty()) {
            return "导购会话";
        }
        return value.length() > 18 ? value.substring(0, 18) + "..." : value;
    }

    private boolean isAuthExpired(Throwable error) {
        return error instanceof ApiClient.ApiException && ((ApiClient.ApiException) error).statusCode == 401;
    }

    private String readableErrorMessage(Throwable error) {
        if (error == null) {
            return "未知错误";
        }
        String message = error.getMessage();
        if (message != null && !message.trim().isEmpty()) {
            return message.trim();
        }
        String type = error.getClass().getSimpleName();
        return type == null || type.trim().isEmpty() ? "未知错误" : type;
    }

    private String safe(String value) {
        return value == null ? "" : value;
    }
}
