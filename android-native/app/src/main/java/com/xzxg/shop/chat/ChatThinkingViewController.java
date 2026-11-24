package com.xzxg.shop.chat;

import static com.xzxg.shop.ui.ShopUi.rounded;

import com.xzxg.shop.ui.ShopUi;

import android.animation.AnimatorListenerAdapter;
import android.animation.ValueAnimator;
import android.content.Context;
import android.graphics.Color;
import android.graphics.Typeface;
import android.view.Gravity;
import android.view.View;
import android.view.ViewGroup;
import android.view.animation.DecelerateInterpolator;
import android.widget.HorizontalScrollView;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;

import org.json.JSONArray;
import org.json.JSONObject;

import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.function.Consumer;
import java.util.function.Supplier;

final class ChatThinkingViewController {
    private final Context context;
    private final Supplier<ScrollView> chatScroll;
    private final Runnable scrollBottom;
    private final Consumer<JSONObject> appendThinkingSegment;
    private ThinkingViewState activeThinking;
    private boolean activeAssistantAnswerStarted;

    ChatThinkingViewController(Context context, Supplier<ScrollView> chatScroll,
                               Runnable scrollBottom, Consumer<JSONObject> appendThinkingSegment) {
        this.context = context;
        this.chatScroll = chatScroll;
        this.scrollBottom = scrollBottom;
        this.appendThinkingSegment = appendThinkingSegment;
    }

    private static final class ThinkingViewState {
        LinearLayout container;
        TextView header;
        LinearLayout detail;
        boolean expanded = true;
        boolean completed;
        boolean segmentSaved;
        boolean userToggled;
        boolean hasRendered;
        boolean lastRenderedExpanded = true;
        ValueAnimator detailAnimator;
        final Map<String, ThinkingStageState> stages = new HashMap<>();
    }

    private static final class ThinkingStageState {
        String stage;
        String title;
        String status = "pending";
        final StringBuilder text = new StringBuilder();
        JSONArray items = new JSONArray();
        LinearLayout row;
        TextView markerView;
        TextView titleView;
        TextView bodyView;
        LinearLayout itemList;
    }

    void resetForAnswer() {
        clearActiveView();
        activeAssistantAnswerStarted = false;
    }

    void clearActiveView() {
        activeThinking = null;
    }

    boolean hasActiveView() {
        return activeThinking != null;
    }

    void saveActiveThinkingSegment() {
        if (activeThinking != null) {
            appendThinkingSegment.accept(thinkingToJson(activeThinking));
            activeThinking.segmentSaved = true;
        }
    }

    void applyThinkingDelta(LinearLayout parent, String rawStage, JSONObject source) {
        ThinkingViewState thinking = ensureThinkingView(parent);
        String stageKey = thinkingStageKey(rawStage);
        ThinkingStageState stage = ensureThinkingStage(thinking, stageKey);
        activateThinkingStage(thinking, stageKey);
        String title = source.optString("title", "");
        if (!title.trim().isEmpty()) {
            stage.title = thinkingStageTitle(stageKey, title);
        }
        String status = normalizeThinkingStatus(source.optString("status", ""));
        if (!status.trim().isEmpty()) {
            stage.status = status;
        } else if ("pending".equals(stage.status)) {
            stage.status = "running";
        }
        String delta = thinkingStageTextFromEvent(source);
        if ("answer_summary".equals(stageKey)) {
            stage.text.setLength(0);
            stage.text.append("总结答案完成");
        } else if (!delta.trim().isEmpty()) {
            if (stage.text.length() > 0 && !stage.text.toString().endsWith(delta.trim())) {
                stage.text.append('\n');
            }
            if (!stage.text.toString().endsWith(delta.trim())) {
                stage.text.append(delta.trim());
            }
        }
        JSONArray items = source.optJSONArray("items");
        if (items == null) {
            items = source.optJSONArray("products");
        }
        if (items != null) {
            stage.items = items;
        }
        renderThinkingView(thinking);
        if (activeAssistantAnswerStarted && isThinkingComplete(thinking) && !thinking.completed) {
            completeThinkingView();
        }
    }

    void applyThinkingStatus(LinearLayout parent, String value) {
        ThinkingViewState thinking = ensureThinkingView(parent);
        String stageKey = thinkingStageKeyFromStatus(value);
        ThinkingStageState stage = ensureThinkingStage(thinking, stageKey);
        activateThinkingStage(thinking, stageKey);
        if ("pending".equals(stage.status)) {
            stage.status = "running";
        }
        if (stage.text.length() == 0) {
            stage.text.append(value);
        } else if (!stage.text.toString().contains(value)) {
            stage.text.append('\n').append(value);
        }
        renderThinkingView(thinking);
    }

    private String thinkingStageKeyFromStatus(String text) {
        String value = text == null ? "" : text.trim().toLowerCase();
        if (value.contains("买手") || value.contains("经验") || value.contains("查询") || value.contains("检索") || value.contains("商品") || value.contains("知识库") || value.contains("工具")) {
            return "buyer_experience";
        }
        if (value.contains("总结") || value.contains("答案") || value.contains("回答") || value.contains("整理")) {
            return "answer_summary";
        }
        return "user_need";
    }

    static String normalizeThinkingStatus(String status) {
        String value = status == null ? "" : status.trim().toLowerCase();
        if (value.isEmpty()) {
            return "";
        }
        if ("done".equals(value) || "complete".equals(value) || "finished".equals(value) || "success".equals(value)) {
            return "completed";
        }
        if ("doing".equals(value) || "active".equals(value) || "in_progress".equals(value)) {
            return "running";
        }
        return value;
    }

    void startFallbackThinkingTimeline(LinearLayout parent, String title) {
        ThinkingViewState thinking = ensureThinkingView(parent);
        ThinkingStageState userNeed = ensureThinkingStage(thinking, "user_need");
        userNeed.status = "completed";
        title = title.trim();
        if (!title.isEmpty()) {
            userNeed.text.append("已理解用户需求：").append(title);
        } else {
            userNeed.text.append("已理解用户本轮导购需求。");
        }
        thinking.expanded = true;
        renderThinkingView(thinking);
    }

    private ThinkingViewState ensureThinkingView(LinearLayout parent) {
        if (activeThinking != null && activeThinking.container != null) {
            return activeThinking;
        }
        ThinkingViewState thinking = new ThinkingViewState();
        thinking.container = new LinearLayout(context);
        thinking.container.setOrientation(LinearLayout.VERTICAL);
        thinking.container.setPadding(0, dp(6), 0, dp(8));
        thinking.header = new TextView(context);
        thinking.header.setTextSize(15);
        thinking.header.setTextColor(Color.rgb(75, 85, 99));
        thinking.header.setGravity(Gravity.CENTER_VERTICAL);
        thinking.header.setPadding(0, dp(6), 0, dp(6));
        thinking.header.setOnClickListener(v -> {
            ScrollView scroll = chatScroll.get();
            int beforeScrollY = scroll == null ? 0 : scroll.getScrollY();
            thinking.expanded = !thinking.expanded;
            thinking.userToggled = true;
            renderThinkingView(thinking, true, true);
            if (scroll != null) {
                scroll.post(() -> chatScroll.get().setScrollY(beforeScrollY));
            }
        });
        thinking.detail = new LinearLayout(context);
        thinking.detail.setOrientation(LinearLayout.VERTICAL);
        thinking.container.addView(thinking.header, new LinearLayout.LayoutParams(-1, -2));
        thinking.container.addView(thinking.detail, new LinearLayout.LayoutParams(-1, -2));
        if (parent != null) {
            parent.addView(thinking.container, new LinearLayout.LayoutParams(-1, -2));
        }
        activeThinking = thinking;
        return thinking;
    }

    private ThinkingStageState ensureThinkingStage(ThinkingViewState thinking, String key) {
        String stageKey = thinkingStageKey(key);
        ThinkingStageState stage = thinking.stages.get(stageKey);
        if (stage != null) {
            return stage;
        }
        stage = new ThinkingStageState();
        stage.stage = stageKey;
        stage.title = thinkingStageTitle(stageKey, "");
        thinking.stages.put(stageKey, stage);
        return stage;
    }

    private void activateThinkingStage(ThinkingViewState thinking, String stageKey) {
        if (thinking == null) {
            return;
        }
        int activeIndex = thinkingStageIndex(stageKey);
        for (ThinkingStageState existing : thinking.stages.values()) {
            if (existing == null || existing.stage == null) {
                continue;
            }
            int existingIndex = thinkingStageIndex(existing.stage);
            if (activeIndex >= 0 && existingIndex >= 0 && existingIndex < activeIndex && !"failed".equals(existing.status)) {
                existing.status = "completed";
            }
        }
        ThinkingStageState activeStage = ensureThinkingStage(thinking, stageKey);
        if (!"completed".equals(activeStage.status) && !"failed".equals(activeStage.status)) {
            activeStage.status = "running";
        }
    }

    private void renderThinkingView(ThinkingViewState thinking) {
        renderThinkingView(thinking, false);
    }

    private void renderThinkingView(ThinkingViewState thinking, boolean preserveScroll) {
        renderThinkingView(thinking, preserveScroll, false);
    }

    private void renderThinkingView(ThinkingViewState thinking, boolean preserveScroll, boolean animateExpansion) {
        if (thinking == null || thinking.header == null || thinking.detail == null) {
            return;
        }
        boolean wasRendered = thinking.hasRendered;
        boolean wasExpanded = wasRendered && thinking.lastRenderedExpanded;
        String headerText = thinking.completed ? "✦  已完成思考 " : "✦  正在思考 ";
        thinking.header.setTextColor(thinking.completed ? Color.rgb(156, 163, 175) : Color.rgb(107, 114, 128));
        thinking.header.setText(headerText + (thinking.expanded ? "收起" : "展开"));
        if (thinking.detailAnimator != null) {
            thinking.detailAnimator.cancel();
            thinking.detailAnimator = null;
        }
        if (thinking.expanded) {
            populateThinkingDetail(thinking);
            boolean shouldAnimate = animateExpansion && wasRendered && !wasExpanded;
            if (shouldAnimate) {
                animateThinkingDetail(thinking, true, preserveScroll);
            } else {
                setThinkingDetailExpandedNow(thinking, true);
                if (!preserveScroll) {
                    scrollBottom.run();
                }
            }
        } else {
            boolean shouldAnimate = animateExpansion && wasRendered && wasExpanded && thinking.detail.getVisibility() == View.VISIBLE;
            if (shouldAnimate) {
                populateThinkingDetail(thinking);
                animateThinkingDetail(thinking, false, preserveScroll);
            } else {
                setThinkingDetailExpandedNow(thinking, false);
                if (!preserveScroll) {
                    scrollBottom.run();
                }
            }
        }
        thinking.hasRendered = true;
        thinking.lastRenderedExpanded = thinking.expanded;
    }

    private void populateThinkingDetail(ThinkingViewState thinking) {
        thinking.detail.setVisibility(View.VISIBLE);
        thinking.detail.removeAllViews();
        for (String key : thinkingStageOrder()) {
            ThinkingStageState stage = thinking.stages.get(key);
            if (stage == null) {
                continue;
            }
            ensureThinkingStageViews(stage);
            updateThinkingStageViews(stage);
            LinearLayout.LayoutParams rowParams = new LinearLayout.LayoutParams(-1, -2);
            rowParams.setMargins(0, 0, 0, dp(14));
            thinking.detail.addView(stage.row, rowParams);
        }
    }

    private void setThinkingDetailExpandedNow(ThinkingViewState thinking, boolean expanded) {
        ViewGroup.LayoutParams params = thinking.detail.getLayoutParams();
        if (params == null) {
            params = new LinearLayout.LayoutParams(-1, -2);
        }
        params.height = ViewGroup.LayoutParams.WRAP_CONTENT;
        thinking.detail.setLayoutParams(params);
        thinking.detail.setAlpha(1f);
        if (expanded) {
            thinking.detail.setVisibility(View.VISIBLE);
        } else {
            thinking.detail.setVisibility(View.GONE);
            thinking.detail.removeAllViews();
        }
    }

    private void animateThinkingDetail(ThinkingViewState thinking, boolean expanding, boolean preserveScroll) {
        int startHeight;
        int endHeight;
        if (expanding) {
            startHeight = 0;
            endHeight = measuredThinkingDetailHeight(thinking);
            thinking.detail.setVisibility(View.VISIBLE);
            thinking.detail.setAlpha(0f);
        } else {
            startHeight = thinking.detail.getHeight();
            if (startHeight <= 0) {
                startHeight = measuredThinkingDetailHeight(thinking);
            }
            endHeight = 0;
            thinking.detail.setVisibility(View.VISIBLE);
            thinking.detail.setAlpha(1f);
        }
        if (endHeight <= 0 && expanding) {
            setThinkingDetailExpandedNow(thinking, true);
            return;
        }
        ViewGroup.LayoutParams params = thinking.detail.getLayoutParams();
        if (params == null) {
            params = new LinearLayout.LayoutParams(-1, startHeight);
        }
        params.height = startHeight;
        thinking.detail.setLayoutParams(params);
        ValueAnimator animator = ValueAnimator.ofInt(startHeight, endHeight);
        animator.setDuration(expanding ? 220 : 180);
        animator.setInterpolator(new DecelerateInterpolator());
        animator.addUpdateListener(animation -> {
            int height = (int) animation.getAnimatedValue();
            ViewGroup.LayoutParams layoutParams = thinking.detail.getLayoutParams();
            layoutParams.height = height;
            thinking.detail.setLayoutParams(layoutParams);
            float fraction = animation.getAnimatedFraction();
            thinking.detail.setAlpha(expanding ? fraction : (1f - fraction));
            if (!preserveScroll) {
                scrollBottom.run();
            }
        });
        animator.addListener(new AnimatorListenerAdapter() {
            @Override
            public void onAnimationEnd(android.animation.Animator animation) {
                if (thinking.detailAnimator != animation) {
                    return;
                }
                thinking.detailAnimator = null;
                setThinkingDetailExpandedNow(thinking, expanding);
                if (!preserveScroll) {
                    scrollBottom.run();
                }
            }

            @Override
            public void onAnimationCancel(android.animation.Animator animation) {
                if (thinking.detailAnimator == animation) {
                    thinking.detailAnimator = null;
                }
            }
        });
        thinking.detailAnimator = animator;
        animator.start();
    }

    private int measuredThinkingDetailHeight(ThinkingViewState thinking) {
        int width = thinking.detail.getWidth();
        if (width <= 0 && thinking.container != null) {
            width = thinking.container.getWidth();
        }
        if (width <= 0) {
            width = Math.max(1, context.getResources().getDisplayMetrics().widthPixels - dp(32));
        }
        int widthSpec = View.MeasureSpec.makeMeasureSpec(width, View.MeasureSpec.EXACTLY);
        int heightSpec = View.MeasureSpec.makeMeasureSpec(0, View.MeasureSpec.UNSPECIFIED);
        thinking.detail.measure(widthSpec, heightSpec);
        return thinking.detail.getMeasuredHeight();
    }

    private void ensureThinkingStageViews(ThinkingStageState stage) {
        if (stage.row != null) {
            return;
        }
        stage.row = new LinearLayout(context);
        stage.row.setOrientation(LinearLayout.HORIZONTAL);
        stage.row.setGravity(Gravity.TOP);
        stage.row.setPadding(0, dp(6), 0, dp(10));
        stage.markerView = new TextView(context);
        stage.markerView.setTextSize(14);
        stage.markerView.setGravity(Gravity.CENTER);
        stage.markerView.setIncludeFontPadding(false);
        stage.markerView.setLineSpacing(1, 1);
        stage.markerView.setTextColor(Color.rgb(156, 163, 175));
        stage.row.addView(stage.markerView, new LinearLayout.LayoutParams(dp(28), dp(24)));
        LinearLayout body = new LinearLayout(context);
        body.setOrientation(LinearLayout.VERTICAL);
        stage.titleView = new TextView(context);
        stage.titleView.setTextSize(16);
        stage.titleView.setTextColor(Color.rgb(107, 114, 128));
        stage.titleView.setGravity(Gravity.CENTER_VERTICAL);
        stage.titleView.setIncludeFontPadding(false);
        stage.titleView.setPadding(0, 0, 0, 0);
        stage.titleView.setMinHeight(dp(24));
        stage.bodyView = new TextView(context);
        stage.bodyView.setTextSize(14);
        stage.bodyView.setTextColor(Color.rgb(145, 151, 161));
        stage.bodyView.setLineSpacing(4, 1);
        stage.bodyView.setPadding(0, dp(5), 0, 0);
        stage.itemList = new LinearLayout(context);
        stage.itemList.setOrientation(LinearLayout.VERTICAL);
        body.addView(stage.titleView, new LinearLayout.LayoutParams(-1, dp(24)));
        body.addView(stage.bodyView, new LinearLayout.LayoutParams(-1, -2));
        body.addView(stage.itemList, new LinearLayout.LayoutParams(-1, -2));
        stage.row.addView(body, new LinearLayout.LayoutParams(0, -2, 1));
    }

    private void updateThinkingStageViews(ThinkingStageState stage) {
        boolean done = "completed".equals(stage.status);
        boolean running = "running".equals(stage.status);
        stage.markerView.setText(done ? "✓" : (running ? "●" : "○"));
        stage.markerView.setTextColor(done ? Color.rgb(120, 130, 145) : (running ? Color.rgb(17, 24, 39) : Color.rgb(180, 187, 198)));
        String suffix = done ? "完成" : (running ? "中" : "");
        stage.titleView.setText(stage.title + suffix);
        stage.titleView.setTextColor(done || running ? Color.rgb(93, 101, 115) : Color.rgb(156, 163, 175));
        String body = stage.text.toString().trim();
        stage.bodyView.setText(body);
        stage.bodyView.setVisibility(body.isEmpty() ? View.GONE : View.VISIBLE);
        stage.itemList.removeAllViews();
        if ("buyer_experience".equals(stage.stage) && stage.items.length() > 0) {
            HorizontalScrollView scroll = new HorizontalScrollView(context);
            scroll.setHorizontalScrollBarEnabled(false);
            LinearLayout cards = new LinearLayout(context);
            cards.setOrientation(LinearLayout.HORIZONTAL);
            for (int i = 0; i < stage.items.length(); i++) {
                JSONObject item = stage.items.optJSONObject(i);
                if (item == null) {
                    continue;
                }
                LinearLayout card = thinkingExperienceCard(item);
                LinearLayout.LayoutParams params = new LinearLayout.LayoutParams(dp(190), -2);
                params.setMargins(0, dp(6), dp(10), 0);
                cards.addView(card, params);
            }
            scroll.addView(cards);
            stage.itemList.addView(scroll, new LinearLayout.LayoutParams(-1, -2));
        }
    }

    private LinearLayout thinkingExperienceCard(JSONObject item) {
        LinearLayout card = new LinearLayout(context);
        card.setOrientation(LinearLayout.VERTICAL);
        card.setPadding(dp(12), dp(10), dp(12), dp(10));
        card.setBackground(rounded(Color.rgb(248, 249, 251), dp(10)));
        TextView title = strong(item.optString("title", item.optString("name", "买手经验")));
        title.setTextSize(14);
        card.addView(title, new LinearLayout.LayoutParams(-1, -2));
        String summaryText = item.optString("summary",
                item.optString("recommendReason",
                        item.optString("recommend_reason",
                                item.optString("content", item.optString("text", "")))));
        String price = item.optString("price", "");
        if (!price.trim().isEmpty()) {
            summaryText = summaryText.trim().isEmpty() ? ("价格：" + price) : (summaryText + "\n价格：" + price);
        }
        TextView summary = muted(summaryText);
        summary.setTextSize(13);
        summary.setMaxLines(4);
        card.addView(summary, new LinearLayout.LayoutParams(-1, -2));
        return card;
    }

    void completeThinkingView() {
        if (activeThinking == null) {
            return;
        }
        boolean animateCollapse = !activeThinking.completed && !activeThinking.userToggled;
        activeThinking.completed = true;
        markKnownThinkingStagesCompleted(activeThinking);
        if (!activeThinking.userToggled) {
            activeThinking.expanded = false;
        }
        renderThinkingView(activeThinking, false, animateCollapse);
        if (!activeThinking.segmentSaved) {
            saveActiveThinkingSegment();
        }
    }

    void beginAssistantAnswer() {
        if (activeAssistantAnswerStarted) {
            return;
        }
        activeAssistantAnswerStarted = true;
        completeThinkingView();
    }

    private void markKnownThinkingStagesCompleted(ThinkingViewState thinking) {
        for (ThinkingStageState stage : thinking.stages.values()) {
            if (!"failed".equals(stage.status)) {
                stage.status = "completed";
            }
            if ("answer_summary".equals(stage.stage) && stage.text.length() == 0) {
                stage.text.append("总结答案完成");
            }
        }
    }

    private boolean isThinkingComplete(ThinkingViewState thinking) {
        if (thinking == null) {
            return false;
        }
        ThinkingStageState answer = thinking.stages.get("answer_summary");
        return answer != null && "completed".equals(answer.status);
    }

    private JSONObject thinkingToJson(ThinkingViewState thinking) {
        JSONObject value = new JSONObject();
        if (thinking == null || thinking.stages.isEmpty()) {
            return value;
        }
        try {
            value.put("completed", thinking.completed);
            JSONArray stages = new JSONArray();
            for (String key : thinkingStageOrder()) {
                ThinkingStageState stage = thinking.stages.get(key);
                if (stage == null) {
                    continue;
                }
                JSONObject item = new JSONObject();
                item.put("stage", stage.stage);
                item.put("title", stage.title);
                item.put("status", stage.status);
                item.put("text", stage.text.toString());
                item.put("items", new JSONArray(stage.items.toString()));
                stages.put(item);
            }
            value.put("stages", stages);
        } catch (Exception ignored) {
        }
        return value;
    }

    private String[] thinkingStageOrder() {
        return new String[]{"user_need", "buyer_experience", "answer_summary"};
    }

    private int thinkingStageIndex(String stage) {
        String key = thinkingStageKey(stage);
        String[] order = thinkingStageOrder();
        for (int i = 0; i < order.length; i++) {
            if (order[i].equals(key)) {
                return i;
            }
        }
        return -1;
    }

    private String thinkingStageKey(String stage) {
        if ("buyer_experience".equals(stage) || "answer_summary".equals(stage) || "user_need".equals(stage)) {
            return stage;
        }
        if ("intent".equals(stage) || "query_rewrite".equals(stage)) {
            return "user_need";
        }
        if ("retrieve".equals(stage) || "retrieval".equals(stage) || "tool".equals(stage) || "skill".equals(stage)) {
            return "buyer_experience";
        }
        if ("answer".equals(stage) || "done".equals(stage)) {
            return "answer_summary";
        }
        return "user_need";
    }

    private String thinkingStageTitle(String stage, String fallback) {
        if ("buyer_experience".equals(stage)) {
            return "查询买手团经验";
        }
        if ("answer_summary".equals(stage)) {
            return "总结答案";
        }
        return "分析用户需求";
    }

    static String thinkingStageTextFromEvent(JSONObject event) {
        if (event == null) {
            return "";
        }
        String[] keys = new String[]{"delta", "text", "content", "summary", "message", "description"};
        for (String key : keys) {
            String value = event.optString(key, "");
            if (value != null && !value.trim().isEmpty()) {
                return value.trim();
            }
        }
        return "";
    }

    void collectHistoricalThinkingSegment(JSONArray thoughts, JSONObject segment) {
        if (thoughts == null || segment == null) {
            return;
        }
        JSONObject thought = segment.optJSONObject("thought");
        if (thought != null) {
            thoughts.put(thought);
            return;
        }
        JSONObject thinking = segment.optJSONObject("thinking");
        if (thinking == null) {
            return;
        }
        JSONArray stages = thinking.optJSONArray("stages");
        if (stages == null) {
            return;
        }
        for (int i = 0; i < stages.length(); i++) {
            JSONObject item = stages.optJSONObject(i);
            if (item == null) {
                continue;
            }
            try {
                JSONObject converted = new JSONObject();
                String stage = item.optString("stage", "");
                converted.put("id", stage);
                converted.put("title", historicalThinkingStageTitle(historicalThinkingStageKey(stage), item.optString("title", "")));
                converted.put("status", normalizedHistoricalThinkingStatus(item.optString("status", "done")));
                converted.put("summary", historicalThinkingSummary(item));
                converted.put("order", historicalThinkingOrder(stage, i + 1));
                thoughts.put(converted);
            } catch (Exception ignored) {
            }
        }
    }

    JSONArray flushHistoricalThinkingPanel(LinearLayout parent, JSONArray thoughts, ScrollView scrollView) {
        if (parent == null || thoughts == null || thoughts.length() == 0) {
            return new JSONArray();
        }
        renderStoredThinking(parent, thoughts, scrollView);
        return new JSONArray();
    }

    private void renderStoredThinking(LinearLayout parent, JSONArray thoughts, ScrollView scrollView) {
        LinearLayout panel = new LinearLayout(context);
        panel.setOrientation(LinearLayout.VERTICAL);
        panel.setPadding(dp(4), dp(6), dp(4), dp(6));
        panel.setBackgroundColor(Color.TRANSPARENT);
        int bubbleWidth = (int) (context.getResources().getDisplayMetrics().widthPixels * 0.82f);
        LinearLayout.LayoutParams params = new LinearLayout.LayoutParams(bubbleWidth, ViewGroup.LayoutParams.WRAP_CONTENT);
        params.gravity = Gravity.LEFT;
        params.setMargins(0, dp(4), 0, dp(8));

        TextView title = new TextView(context);
        title.setTextSize(15);
        title.setTypeface(Typeface.DEFAULT);
        title.setTextColor(Color.rgb(156, 163, 175));
        panel.addView(title, new LinearLayout.LayoutParams(-1, -2));

        LinearLayout list = new LinearLayout(context);
        list.setOrientation(LinearLayout.VERTICAL);
        LinearLayout.LayoutParams listParams = new LinearLayout.LayoutParams(-1, -2);
        listParams.topMargin = dp(8);
        panel.addView(list, listParams);

        List<JSONObject> steps = sortedHistoricalThinkingSteps(thoughts);
        final boolean[] expanded = {false};
        final Runnable[] render = new Runnable[1];
        render[0] = () -> {
            String action = expanded[0] ? "收起" : "展开";
            title.setText("✦  已完成思考  " + action);
            list.removeAllViews();
            list.setVisibility(expanded[0] ? View.VISIBLE : View.GONE);
            if (!expanded[0]) {
                return;
            }
            for (JSONObject step : steps) {
                list.addView(historicalThinkingStepView(step));
            }
        };
        title.setOnClickListener(v -> {
            int beforeScrollY = scrollView == null ? 0 : scrollView.getScrollY();
            expanded[0] = !expanded[0];
            render[0].run();
            if (scrollView != null) {
                scrollView.post(() -> scrollView.setScrollY(beforeScrollY));
            }
        });
        render[0].run();
        parent.addView(panel, params);
    }

    private View historicalThinkingStepView(JSONObject step) {
        LinearLayout wrap = new LinearLayout(context);
        wrap.setOrientation(LinearLayout.HORIZONTAL);
        wrap.setPadding(0, dp(4), 0, dp(4));

        String status = normalizedHistoricalThinkingStatus(step == null ? "" : step.optString("status", "completed"));
        TextView icon = new TextView(context);
        icon.setText("failed".equals(status) ? "!" : "✓");
        icon.setTextSize(16);
        icon.setGravity(Gravity.TOP | Gravity.CENTER_HORIZONTAL);
        icon.setTextColor("failed".equals(status) ? Color.rgb(220, 38, 38) : Color.rgb(143, 150, 165));
        wrap.addView(icon, new LinearLayout.LayoutParams(dp(24), -2));

        LinearLayout body = new LinearLayout(context);
        body.setOrientation(LinearLayout.VERTICAL);
        TextView title = new TextView(context);
        title.setText((step == null ? "处理步骤" : step.optString("title", "处理步骤")) + ("failed".equals(status) ? "失败" : "完成"));
        title.setTextSize(15);
        title.setTextColor(Color.rgb(75, 85, 99));
        title.setTypeface(Typeface.DEFAULT_BOLD);
        body.addView(title, new LinearLayout.LayoutParams(-1, -2));

        String text = step == null ? "" : step.optString("summary", step.optString("detail", ""));
        if (!text.trim().isEmpty()) {
            TextView summary = new TextView(context);
            summary.setText(text.trim());
            summary.setTextSize(14);
            summary.setTextColor(Color.rgb(138, 145, 158));
            summary.setLineSpacing(4, 1);
            LinearLayout.LayoutParams summaryParams = new LinearLayout.LayoutParams(-1, -2);
            summaryParams.topMargin = dp(5);
            body.addView(summary, summaryParams);
        }
        wrap.addView(body, new LinearLayout.LayoutParams(0, -2, 1));
        return wrap;
    }

    private String normalizedHistoricalThinkingStatus(String status) {
        if (status == null || status.trim().isEmpty()) {
            return "completed";
        }
        String value = status.trim();
        if ("error".equals(value)) {
            return "failed";
        }
        return value;
    }

    private List<JSONObject> sortedHistoricalThinkingSteps(JSONArray thoughts) {
        List<JSONObject> steps = new ArrayList<>();
        if (thoughts != null) {
            for (int i = 0; i < thoughts.length(); i++) {
                JSONObject step = thoughts.optJSONObject(i);
                if (step != null) {
                    steps.add(step);
                }
            }
        }
        steps.sort((a, b) -> {
            int orderA = a.optInt("order", 99);
            int orderB = b.optInt("order", 99);
            if (orderA != orderB) {
                return orderA - orderB;
            }
            return a.optString("id", "").compareTo(b.optString("id", ""));
        });
        return steps;
    }

    private String historicalThinkingSummary(JSONObject item) {
        if (item == null) {
            return "";
        }
        String text = item.optString("text", "");
        if (!text.trim().isEmpty()) {
            return text.trim();
        }
        JSONArray items = item.optJSONArray("items");
        if (items == null || items.length() == 0) {
            return item.optString("summary", item.optString("detail", "")).trim();
        }
        StringBuilder summary = new StringBuilder();
        for (int i = 0; i < items.length(); i++) {
            JSONObject child = items.optJSONObject(i);
            if (child == null) {
                continue;
            }
            String title = child.optString("title", child.optString("text", ""));
            if (title.trim().isEmpty()) {
                continue;
            }
            if (summary.length() > 0) {
                summary.append("\n");
            }
            summary.append(title.trim());
        }
        return summary.toString();
    }

    private int historicalThinkingOrder(String id, int fallback) {
        String key = historicalThinkingStageKey(id);
        if ("intent".equals(id) || "user_need".equals(key)) {
            return 1;
        }
        if ("retrieve".equals(id) || "buyer_experience".equals(key)) {
            return 2;
        }
        if ("answer".equals(id) || "answer_summary".equals(key)) {
            return 3;
        }
        return fallback;
    }

    private String historicalThinkingStageKey(String stage) {
        if ("buyer_experience".equals(stage) || "answer_summary".equals(stage) || "user_need".equals(stage)) {
            return stage;
        }
        if ("intent".equals(stage) || "query_rewrite".equals(stage)) {
            return "user_need";
        }
        if ("retrieval".equals(stage) || "tool".equals(stage)) {
            return "buyer_experience";
        }
        if ("answer".equals(stage) || "done".equals(stage)) {
            return "answer_summary";
        }
        return "user_need";
    }

    private String historicalThinkingStageTitle(String stage, String fallback) {
        if (fallback != null && !fallback.trim().isEmpty()) {
            return fallback.trim();
        }
        if ("buyer_experience".equals(stage)) {
            return "查询买手团经验";
        }
        if ("answer_summary".equals(stage)) {
            return "总结答案";
        }
        return "分析用户需求";
    }

    private int dp(int value) {
        return ShopUi.dp(context, value);
    }

    private TextView strong(String text) {
        return ShopUi.strong(context, text);
    }

    private TextView muted(String text) {
        return ShopUi.muted(context, text);
    }
}
