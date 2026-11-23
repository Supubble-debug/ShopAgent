package com.xzxg.shop.chat;

import android.os.Handler;
import com.xzxg.shop.network.ApiClient;
import com.xzxg.shop.storage.LocalChatStore;
import org.json.JSONArray;
import org.json.JSONObject;

public final class AgentRecoveryTest {
    private static int passed;
    private static void check(boolean condition, String message) { if (!condition) throw new AssertionError(message); }
    private static JSONObject event(long seq, String type) { return new JSONObject().put("run_id", "run").put("seq", seq).put("type", type); }
    private static final class UI implements AgentStreamController.Listener {
        final AgentStreamController controller;
        String text = "", status = ""; int cards, failures;
        UI(AgentStreamController controller) { this.controller = controller; }
        public void onSessionSyncRequested(String l,String s,String t,String summary) {}
        public void onServerSessionCreated(String l,String s) {}
        public void onStreamStarting(String l,String s,String t) { text=""; cards=0; }
        public void onEvent(String l,JSONObject e) {
            if ("text_delta".equals(e.optString("type"))) text+=e.optString("delta");
            if ("block_delta".equals(e.optString("type"))) cards++;
            JSONObject snapshot=e.optJSONObject("snapshot");
            if (snapshot!=null) { text=snapshot.optString("content"); JSONArray blocks=snapshot.optJSONArray("blocks"); cards=blocks==null?0:blocks.length(); }
            if ("message_end".equals(e.optString("type")) || ("snapshot".equals(e.optString("type")) && !"running".equals(e.optString("run_status")))) {
                status=e.optString("run_status"); controller.reset();
            }
        }
        public void onAuthExpired() { failures++; controller.reset(); }
        public void onCreateSessionFailed(String m,Throwable e) { failures++; controller.reset(); }
        public void onStreamFailed(String m,Throwable e) { failures++; controller.reset(); }
    }
    private static UI start(AgentStreamController controller,ApiClient api,LocalChatStore store) {
        UI ui=new UI(controller);controller.start(api,store,"local","server","question",new JSONArray(),ui);Handler.drain();return ui;
    }
    private static JSONObject snapshot(long seq,String status) {
        JSONObject s=new JSONObject().put("content","AB").put("blocks",new JSONArray().put(new JSONObject().put("type","product_card")));
        return event(seq,"message_end").put("run_status",status).put("snapshot",s);
    }
    private static void initial(ApiClient api) {
        api.latest().onEvent(event(1,"message_start"));
        api.latest().onEvent(event(2,"text_delta").put("delta","A"));Handler.drain();
    }
    private static void networkAndGap() {
        Handler.clear();ApiClient api=new ApiClient();LocalChatStore store=new LocalChatStore();AgentStreamController c=new AgentStreamController();UI ui=start(c,api,store);initial(api);
        ApiClient.SseCallback old=api.latest();
        old.onEvent(event(3,"block_delta"));Handler.drain();old.onError(new RuntimeException("offline"));Handler.drain();Handler.advance(500);
        check(api.sends==1 && api.subscriptions==1 && api.afterSeq==3,"must attach to original run after continuous cursor");
        old.onEvent(event(4,"text_delta").put("delta","WRONG"));old.onError(new RuntimeException("old error"));Handler.drain();
        check(ui.text.equals("A") && ui.failures==0,"old connection polluted current answer");
        api.latest().onEvent(event(2,"text_delta").put("delta","duplicate"));
        api.latest().onEvent(event(3,"block_delta"));
        api.latest().onEvent(event(5,"text_delta").put("delta","gap"));Handler.drain();Handler.advance(1000);
        check(api.subscriptions==2 && api.afterSeq==3 && ui.cards==1 && ui.text.equals("A"),"duplicate or gap was applied");
        api.latest().onEvent(event(4,"text_delta").put("delta","B"));api.latest().onEvent(snapshot(5,"completed"));Handler.drain();
        check(ui.text.equals("AB") && ui.cards==1 && ui.status.equals("completed") && store.pending==null,"terminal snapshot appended or replay failed");passed++;
    }
    private static void lostLocalCommitAndRecreation() {
        Handler.clear();ApiClient api=new ApiClient();LocalChatStore store=new LocalChatStore();AgentStreamController first=new AgentStreamController();UI old=start(first,api,store);initial(api);
        store.rejectSeq=3;api.latest().onEvent(event(3,"block_delta"));Handler.drain();
        check(old.cards==1 && old.failures==1 && store.pending.optLong("last_seq")==2,"cursor advanced without durable event");
        store.rejectSeq=-1;AgentStreamController restored=new AgentStreamController();UI ui=start(restored,api,store);
        check(api.sends==1 && api.afterSeq==2 && ui.text.equals("A") && ui.cards==0,"recreation did not rebuild saved state");
        api.latest().onEvent(event(3,"block_delta"));api.latest().onEvent(event(4,"text_delta").put("delta","B"));api.latest().onEvent(snapshot(5,"failed"));Handler.drain();
        check(ui.cards==1 && ui.text.equals("AB") && ui.status.equals("failed"),"lagging cursor duplicated state or failure lost");passed++;
    }
    private static void cancelNeverReconnects() throws Exception {
        Handler.clear();ApiClient api=new ApiClient();LocalChatStore store=new LocalChatStore();AgentStreamController c=new AgentStreamController();UI ui=start(c,api,store);
        ApiClient.SseCallback old=api.latest();check(c.requestStop(api),"stop rejected");
        old.onEvent(event(1,"message_start"));old.onError(new RuntimeException("offline"));Handler.drain();Handler.advance(60000);
        for(int n=0;n<100 && api.cancellations==0;n++) Thread.sleep(5);
        for(int n=0;n<100 && store.pending!=null;n++) Thread.sleep(5);
        check(store.pending==null && api.cancellations==1 && api.subscriptions==0 && ui.text.isEmpty(),"confirmed stop did not clear outbox or reconnected");
        // A process can exit before cancellation reaches the server. Its saved
        // cancellation intent must be confirmed instead of resuming generation.
        store=new LocalChatStore();store.prepareOutgoingMessage("local","question",new JSONArray());store.cancelOutgoingMessage("local","stable");
        c.reset();AgentStreamController restored=new AgentStreamController();UI confirmed=start(restored,api,store);
        for(int n=0;n<100 && api.subscriptions==0;n++) {Thread.sleep(5);Handler.drain();}
        check(api.sends==1 && api.subscriptions==1 && api.cancellations==2,"manual cancellation recovery started another execution");
        api.latest().onEvent(snapshot(1,"canceled"));Handler.drain();check(confirmed.status.equals("canceled"),"cancel terminal lost");passed++;
    }
    private static void compactedSnapshotAndBoundedRetry() {
        Handler.clear();ApiClient api=new ApiClient();LocalChatStore store=new LocalChatStore();AgentStreamController c=new AgentStreamController();UI ui=start(c,api,store);initial(api);
        api.latest().onEvent(snapshot(20,"completed").put("type","snapshot"));Handler.drain();
        check(ui.text.equals("AB") && ui.cards==1 && store.pending==null,"compacted snapshot must replace and allow cursor jump");
        Handler.clear();api=new ApiClient();store=new LocalChatStore();c=new AgentStreamController();ui=start(c,api,store);
        for(int i=0;i<9;i++){api.latest().onError(new RuntimeException("offline"));Handler.drain();Handler.advance(10000);}
        check(api.sends==9 && ui.failures==1 && store.pending!=null,"retry cap or persistent identity lost");passed++;
    }
    public static void main(String[] args) throws Exception {
        networkAndGap();lostLocalCommitAndRecreation();cancelNeverReconnects();compactedSnapshotAndBoundedRetry();
        System.out.println("PASS " + passed + " Android controller recovery scenarios (production controller, deterministic network/storage boundaries)");
    }
}
