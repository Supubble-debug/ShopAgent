package android.os;

import java.util.ArrayList;
import java.util.List;

/** Deterministic main-loop scheduler; no timing-sensitive network sleeps. */
public final class Handler {
    private static long now;
    private static final List<Entry> queue = new ArrayList<>();
    private static final class Entry {
        final long at; final Runnable action;
        Entry(long at, Runnable action) { this.at = at; this.action = action; }
    }
    public Handler(Looper looper) {}
    public boolean post(Runnable action) { return postDelayed(action, 0); }
    public synchronized boolean postDelayed(Runnable action, long delay) {
        synchronized (queue) { queue.add(new Entry(now + delay, action)); }
        return true;
    }
    public static void advance(long millis) { now += millis; drain(); }
    public static void drain() {
        for (;;) {
            Entry next = null;
            synchronized (queue) {
                for (Entry entry : queue) if (entry.at <= now) { next = entry; break; }
                if (next == null) return;
                queue.remove(next);
            }
            next.action.run();
        }
    }
    public static void clear() { synchronized (queue) { queue.clear(); now = 0; } }
}
