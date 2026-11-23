package com.xzxg.shop.chat;

/** Independent of Android UI so ordering and replay can be tested on the JVM. */
public final class RunEventCursor {
    public enum Decision { APPLY, DUPLICATE, GAP }
    private long lastSeq;

    public long lastSeq() { return lastSeq; }
    public void reset(long seq) { lastSeq = seq; }

    public Decision inspect(long seq, boolean snapshot) {
        if (snapshot) return seq < lastSeq ? Decision.DUPLICATE : Decision.APPLY;
        if (seq <= lastSeq) return Decision.DUPLICATE;
        return seq == lastSeq + 1 ? Decision.APPLY : Decision.GAP;
    }

    public void applied(long seq) { lastSeq = seq; }
}
