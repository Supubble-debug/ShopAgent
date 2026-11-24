package com.xzxg.shop.chat;

import static com.xzxg.shop.ui.ShopUi.rounded;

import com.xzxg.shop.network.ApiClient;
import com.xzxg.shop.ui.ImageLoader;
import com.xzxg.shop.ui.MarkdownRenderer;
import com.xzxg.shop.ui.ShopUi;

import android.app.Activity;
import android.content.ClipData;
import android.content.ClipboardManager;
import android.content.Context;
import android.graphics.Color;
import android.graphics.drawable.ColorDrawable;
import android.view.Gravity;
import android.view.View;
import android.view.ViewGroup;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;

import org.json.JSONArray;
import org.json.JSONObject;

import java.util.HashMap;
import java.util.HashSet;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.function.BooleanSupplier;
import java.util.function.Consumer;
import java.util.function.Function;
import java.util.regex.Matcher;
import java.util.regex.Pattern;

final class ChatMessageRenderController {
    private final Activity activity;
    private final ApiClient api;
    private final ChatThinkingViewController thinkingViews;
    private final ChatMarkdownRenderer markdownRenderer;
    private final AgentMessageRenderer messageRenderer;
    private final Runnable scrollBottom;
    private final Consumer<String> toast;
    private final AgentMessageRenderer.FollowupListener onFollowupSelected;
    private final Map<String, JSONObject> productDetailCache = new HashMap<>();
    private final Set<String> activeRenderedProductIds = new HashSet<>();
    private View activeCartStateCard;
    private View activeFollowupsView;

    ChatMessageRenderController(Activity activity, ApiClient api, ImageLoader imageLoader,
                                ChatThinkingViewController thinkingViews, Runnable scrollBottom,
                                Consumer<String> toast, AgentMessageRenderer.FollowupListener onFollowupSelected,
                                AgentMessageRenderer.RouteNavigator navigateRoute,
                                AgentMessageRenderer.ProductActions productActions) {
        this.activity = activity;
        this.api = api;
        this.thinkingViews = thinkingViews;
        this.scrollBottom = scrollBottom;
        this.toast = toast;
        this.onFollowupSelected = onFollowupSelected;
        markdownRenderer = new ChatMarkdownRenderer(activity,
                markdown -> sanitizeAgentMarkdown(markdown).visibleMarkdown, this::enableCopy);
        messageRenderer = new AgentMessageRenderer(activity, api, imageLoader, markdownRenderer,
                this::enableCopy, navigateRoute, productActions);
    }

    void clearRenderedProductIds() {
        activeRenderedProductIds.clear();
    }

    void clearActiveCartStateCard() {
        activeCartStateCard = null;
    }

    void clearActiveFollowupsView() {
        activeFollowupsView = null;
    }

    static String trimDanglingProductPunctuation(String text) {
        if (text == null) {
            return "";
        }
        return text.replaceAll("[\\s，。、、,.;；:：]+$", "");
    }

    private void removeDanglingPunctuationFromHistoricalBubble(LinearLayout bubble) {
        if (bubble == null || bubble.getChildCount() == 0) {
            return;
        }
        View last = bubble.getChildAt(bubble.getChildCount() - 1);
        if (!(last instanceof TextView)) {
            return;
        }
        TextView textView = (TextView) last;
        String trimmed = trimDanglingProductPunctuation(textView.getText().toString());
        if (trimmed.trim().isEmpty()) {
            bubble.removeView(last);
            return;
        }
        if (!trimmed.equals(textView.getText().toString())) {
            MarkdownRenderer.setMarkdown(textView, sanitizeAgentMarkdown(trimmed).visibleMarkdown);
        }
    }

    static boolean isCartStateBlock(JSONObject block) {
        return block != null && "cart_state".equals(block.optString("type"));
    }

    private int lastCartStateSegmentIndex(JSONArray segments) {
        int index = -1;
        if (segments == null) {
            return index;
        }
        for (int i = 0; i < segments.length(); i++) {
            JSONObject segment = segments.optJSONObject(i);
            if (segment != null && "block".equals(segment.optString("type")) && isCartStateBlock(segment.optJSONObject("block"))) {
                index = i;
            }
        }
        return index;
    }

    private int lastCartStateBlockIndex(JSONArray blocks) {
        int index = -1;
        if (blocks == null) {
            return index;
        }
        for (int i = 0; i < blocks.length(); i++) {
            if (isCartStateBlock(blocks.optJSONObject(i))) {
                index = i;
            }
        }
        return index;
    }

    void renderAgentBlock(JSONObject block, LinearLayout parent,
                          Function<LinearLayout, LinearLayout> ensureAssistantBubble) {
        if (block == null || parent == null) {
            return;
        }
        String type = block.optString("type");
        if ("markdown".equals(type)) {
            TextView bubble = addBubbleTo(block.optString("content", ""), false, parent);
            MarkdownRenderer.setMarkdown(bubble, sanitizeAgentMarkdown(block.optString("content", "")).visibleMarkdown);
            return;
        }
        if ("product_card".equals(type)) {
            JSONObject product = block.optJSONObject("product");
            if (product != null) {
                String productId = messageRenderer.productField(product, "productId", "product_id", "id", "");
                if (!productId.isEmpty()) {
                    if (activeRenderedProductIds.contains(productId)) {
                        return;
                    }
                    activeRenderedProductIds.add(productId);
                }
                LinearLayout bubble = ensureAssistantBubble.apply(parent);
                bubble.addView(messageRenderer.productCard(product));
                scrollBottom.run();
            }
            return;
        }
        if ("product_refs".equals(type)) {
            renderProductRefs(block.optJSONArray("product_ids"), ensureAssistantBubble.apply(parent));
            return;
        }
        if ("comparison_table".equals(type)) {
            parent.addView(messageRenderer.comparisonCard(block));
            scrollBottom.run();
            return;
        }
        if ("citation".equals(type)) {
            parent.addView(messageRenderer.citationCard(block.optJSONObject("citation")));
            scrollBottom.run();
            return;
        }
        if ("citation_refs".equals(type)) {
            return;
        }
        if ("warning".equals(type)) {
            parent.addView(messageRenderer.warningCard(block.optString("message", block.optString("content", ""))));
            scrollBottom.run();
            return;
        }
        if ("cart_state".equals(type)) {
            if (activeCartStateCard != null && activeCartStateCard.getParent() instanceof ViewGroup) {
                ((ViewGroup) activeCartStateCard.getParent()).removeView(activeCartStateCard);
            }
            activeCartStateCard = messageRenderer.cartStateCard(block.optJSONObject("cart"));
            parent.addView(activeCartStateCard);
            scrollBottom.run();
            return;
        }
        if ("order_summary".equals(type)) {
            parent.addView(messageRenderer.orderSummaryCard(block.optJSONArray("orders")));
            scrollBottom.run();
            return;
        }
        if ("discount_preview".equals(type)) {
            parent.addView(messageRenderer.discountPreviewCard(block));
            scrollBottom.run();
            return;
        }
        if ("coupon_list".equals(type)) {
            parent.addView(messageRenderer.couponListCard(block, onFollowupSelected));
            scrollBottom.run();
            return;
        }
        if ("navigation_action".equals(type)) {
            parent.addView(messageRenderer.navigationActionCard(block));
            scrollBottom.run();
            return;
        }
        if ("review_summary".equals(type)) {
            parent.addView(messageRenderer.reviewSummaryCard(block));
            scrollBottom.run();
            return;
        }
        if ("after_sales_policy".equals(type)) {
            parent.addView(messageRenderer.afterSalesPolicyCard(block));
            scrollBottom.run();
            return;
        }
        String content = block.optString("content", "");
        if (!content.isEmpty()) {
            addBubbleTo(content, false, parent);
        } else if (!type.isEmpty()) {
            parent.addView(messageRenderer.warningCard("暂不支持的内容类型：" + type));
            scrollBottom.run();
        }
    }

    private void renderProductRefs(JSONArray productIds, LinearLayout parent) {
        if (productIds == null || parent == null) {
            return;
        }
        for (int i = 0; i < productIds.length(); i++) {
            String productId = productIds.optString(i, "");
            renderProductRef(productId, parent);
        }
    }

    void renderItemRefs(JSONArray productIds, LinearLayout parent, Runnable trimAssistantPunctuation,
                        Function<LinearLayout, LinearLayout> ensureAssistantBubble) {
        if (productIds == null || productIds.length() == 0) {
            return;
        }
        trimAssistantPunctuation.run();
        renderProductRefs(productIds, ensureAssistantBubble.apply(parent));
    }

    private void renderProductRef(String productId, LinearLayout parent) {
        if (productId == null || productId.trim().isEmpty() || activeRenderedProductIds.contains(productId)) {
            return;
        }
        activeRenderedProductIds.add(productId);
        LinearLayout holder = new LinearLayout(activity);
        holder.setOrientation(LinearLayout.VERTICAL);
        parent.addView(holder, new LinearLayout.LayoutParams(-1, -2));
        JSONObject cached = productDetailCache.get(productId);
        if (cached != null) {
            holder.addView(messageRenderer.productCard(cached));
            scrollBottom.run();
            return;
        }
        TextView loading = muted("正在加载商品信息...");
        holder.addView(loading, new LinearLayout.LayoutParams(-1, dp(32)));
        new Thread(() -> {
            try {
                JSONObject detail = api.productDetail(productId);
                productDetailCache.put(productId, detail);
                activity.runOnUiThread(() -> {
                    if (holder != null) {
                        holder.removeAllViews();
                        holder.addView(messageRenderer.productCard(detail));
                        scrollBottom.run();
                    }
                });
            } catch (Exception error) {
                activity.runOnUiThread(() -> {
                    holder.removeAllViews();
                    holder.addView(messageRenderer.warningCard("商品信息加载失败：" + productId));
                    scrollBottom.run();
                });
            }
        }).start();
    }

    void renderAgentSegments(JSONArray segments, String fallbackContent, String fallbackBlocks,
                             LinearLayout parent, ScrollView scrollView) {
        HistoricalMessageRenderContext context = new HistoricalMessageRenderContext(
                parent, scrollView, assistantOriginalMarkdown(segments, fallbackContent, fallbackBlocks));
        renderAgentSegmentsInternal(context, segments, fallbackContent, fallbackBlocks);
    }

    private String assistantOriginalMarkdown(JSONArray segments, String fallbackContent, String fallbackBlocks) {
        StringBuilder markdown = new StringBuilder();
        if (segments != null && segments.length() > 0) {
            for (int i = 0; i < segments.length(); i++) {
                JSONObject segment = segments.optJSONObject(i);
                if (segment == null) {
                    continue;
                }
                String type = segment.optString("type");
                if ("text".equals(type)) {
                    appendCopyMarkdownPart(markdown, segment.optString("text", ""));
                } else if ("table".equals(type)) {
                    appendCopyMarkdownPart(markdown, segment.optString("markdown", ""));
                } else if ("block".equals(type)) {
                    JSONObject block = segment.optJSONObject("block");
                    if (block != null) {
                        appendCopyMarkdownPart(markdown, block.optString("content", ""));
                    }
                }
            }
        }
        if (markdown.toString().trim().isEmpty()) {
            appendCopyMarkdownPart(markdown, fallbackContent);
        }
        if (markdown.toString().trim().isEmpty()) {
            JSONArray blocks = jsonArray(fallbackBlocks);
            for (int i = 0; i < blocks.length(); i++) {
                JSONObject block = blocks.optJSONObject(i);
                if (block != null) {
                    appendCopyMarkdownPart(markdown, block.optString("content", ""));
                }
            }
        }
        return markdown.toString().trim();
    }

    private void appendCopyMarkdownPart(StringBuilder markdown, String part) {
        if (markdown == null || part == null || part.trim().isEmpty()) {
            return;
        }
        if (markdown.length() > 0) {
            markdown.append("\n\n");
        }
        markdown.append(part.trim());
    }

    private void renderAgentSegmentsInternal(HistoricalMessageRenderContext context, JSONArray segments, String fallbackContent, String fallbackBlocks) {
        if (segments == null || segments.length() == 0) {
            if (fallbackContent != null && !fallbackContent.trim().isEmpty()) {
                renderHistoricalTextSegment(context, fallbackContent);
            }
            renderHistoricalBlocks(context, jsonArray(fallbackBlocks));
            return;
        }
        JSONArray pendingThoughts = new JSONArray();
        int lastCartStateSegmentIndex = lastCartStateSegmentIndex(segments);
        for (int i = 0; i < segments.length(); i++) {
            JSONObject segment = segments.optJSONObject(i);
            if (segment == null) {
                continue;
            }
            String type = segment.optString("type");
            if ("thinking".equals(type)) {
                thinkingViews.collectHistoricalThinkingSegment(pendingThoughts, segment);
                continue;
            }
            pendingThoughts = flushHistoricalThinkingPanel(context, pendingThoughts);
            if ("text".equals(type)) {
                String text = segment.optString("text", "");
                if (!text.trim().isEmpty()) {
                    renderHistoricalTextSegment(context, text);
                }
            } else if ("table".equals(type)) {
                renderHistoricalTableSegment(context, segment.optString("markdown", ""));
            } else if ("block".equals(type)) {
                if (isCartStateBlock(segment.optJSONObject("block")) && i != lastCartStateSegmentIndex) {
                    continue;
                }
                renderHistoricalBlock(context, segment.optJSONObject("block"));
            } else if ("product_refs".equals(type) || "product_card".equals(type)) {
                renderHistoricalBlock(context, segment);
            }
        }
        flushHistoricalThinkingPanel(context, pendingThoughts);
    }

    private JSONArray flushHistoricalThinkingPanel(HistoricalMessageRenderContext context, JSONArray thoughts) {
        if (context == null || context.parent == null || thoughts == null || thoughts.length() == 0) {
            return new JSONArray();
        }
        return thinkingViews.flushHistoricalThinkingPanel(context.parent, thoughts, context.scrollView);
    }

    private void renderHistoricalTextSegment(HistoricalMessageRenderContext context, String text) {
        if (text == null || text.trim().isEmpty()) {
            return;
        }
        LinearLayout bubble = ensureHistoricalMessageBubble(context);
        messageRenderer.renderHistoricalTextSegment(bubble, text);
    }

    private void renderHistoricalTableSegment(HistoricalMessageRenderContext context, String markdown) {
        String cleaned = markdown == null ? "" : markdown.trim();
        if (cleaned.isEmpty()) {
            return;
        }
        LinearLayout bubble = ensureHistoricalMessageBubble(context);
        messageRenderer.renderHistoricalTableSegment(bubble, cleaned);
    }

    private void renderHistoricalBlocks(HistoricalMessageRenderContext context, JSONArray blocks) {
        if (blocks == null) {
            return;
        }
        int lastCartStateIndex = lastCartStateBlockIndex(blocks);
        for (int i = 0; i < blocks.length(); i++) {
            JSONObject block = blocks.optJSONObject(i);
            if (block != null) {
                if (isCartStateBlock(block) && i != lastCartStateIndex) {
                    continue;
                }
                renderHistoricalBlock(context, block);
            }
        }
    }

    private void renderHistoricalBlock(HistoricalMessageRenderContext context, JSONObject block) {
        if (context == null || context.parent == null || block == null) {
            return;
        }
        String type = block.optString("type");
        if ("markdown".equals(type)) {
            renderHistoricalTextSegment(context, block.optString("content", ""));
            return;
        }
        if ("product_card".equals(type)) {
            JSONObject product = block.optJSONObject("product");
            if (product == null) {
                product = block.optJSONObject("data");
            }
            removeDanglingPunctuationFromHistoricalBubble(context.bubble);
            renderHistoricalProductCard(context, product);
            return;
        }
        if ("product_refs".equals(type)) {
            JSONArray ids = block.optJSONArray("product_ids");
            if (ids == null) {
                ids = block.optJSONArray("ids");
            }
            renderHistoricalProductRefs(context, ids);
            return;
        }
        if ("comparison_table".equals(type)) {
            context.parent.addView(messageRenderer.comparisonCard(block));
            return;
        }
        if ("warning".equals(type)) {
            context.parent.addView(messageRenderer.warningCard(block.optString("message", block.optString("content", ""))));
            return;
        }
        if ("cart_state".equals(type)) {
            context.parent.addView(messageRenderer.cartStateCard(block.optJSONObject("cart")));
            return;
        }
        if ("order_summary".equals(type)) {
            context.parent.addView(messageRenderer.orderSummaryCard(block.optJSONArray("orders")));
            return;
        }
        if ("discount_preview".equals(type)) {
            context.parent.addView(messageRenderer.discountPreviewCard(block));
            return;
        }
        if ("coupon_list".equals(type)) {
            context.parent.addView(messageRenderer.couponListCard(block, onFollowupSelected));
            return;
        }
        if ("review_summary".equals(type)) {
            context.parent.addView(messageRenderer.reviewSummaryCard(block));
            return;
        }
        if ("after_sales_policy".equals(type)) {
            context.parent.addView(messageRenderer.afterSalesPolicyCard(block));
            return;
        }
        if ("navigation_action".equals(type)) {
            context.parent.addView(messageRenderer.navigationActionCard(block));
        }
    }

    private void renderHistoricalProductCard(HistoricalMessageRenderContext context, JSONObject product) {
        if (product == null) {
            return;
        }
        String productId = messageRenderer.productField(product, "productId", "product_id", "id", "");
        if (!productId.isEmpty()) {
            if (context.renderedProductIds.contains(productId)) {
                return;
            }
            context.renderedProductIds.add(productId);
        }
        ensureHistoricalMessageBubble(context).addView(messageRenderer.productCard(product));
    }

    private void renderHistoricalProductRefs(HistoricalMessageRenderContext context, JSONArray productIds) {
        if (productIds == null || productIds.length() == 0) {
            return;
        }
        LinearLayout bubble = ensureHistoricalMessageBubble(context);
        removeDanglingPunctuationFromHistoricalBubble(bubble);
        for (int i = 0; i < productIds.length(); i++) {
            String productId = productIds.optString(i, "").trim();
            if (productId.isEmpty() || context.renderedProductIds.contains(productId)) {
                continue;
            }
            context.renderedProductIds.add(productId);
            LinearLayout holder = new LinearLayout(activity);
            holder.setOrientation(LinearLayout.VERTICAL);
            bubble.addView(holder, new LinearLayout.LayoutParams(-1, -2));
            JSONObject cached = productDetailCache.get(productId);
            if (cached != null) {
                holder.addView(messageRenderer.productCard(cached));
                continue;
            }
            holder.addView(muted("正在加载商品信息..."), new LinearLayout.LayoutParams(-1, dp(32)));
            new Thread(() -> {
                try {
                    JSONObject detail = api.productDetail(productId);
                    productDetailCache.put(productId, detail);
                    activity.runOnUiThread(() -> {
                        if (holder.getParent() != null) {
                            holder.removeAllViews();
                            holder.addView(messageRenderer.productCard(detail));
                        }
                    });
                } catch (Exception error) {
                    activity.runOnUiThread(() -> {
                        if (holder.getParent() != null) {
                            holder.removeAllViews();
                            holder.addView(messageRenderer.warningCard("商品信息加载失败：" + productId));
                        }
                    });
                }
            }).start();
        }
    }

    private LinearLayout ensureHistoricalMessageBubble(HistoricalMessageRenderContext context) {
        if (context.bubble != null) {
            return context.bubble;
        }
        context.bubble = messageRenderer.embeddedProductBubble();
        enableCopy(context.bubble, context.copyMarkdown);
        context.parent.addView(context.bubble);
        return context.bubble;
    }

    LinearLayout createAssistantMessageBubble(LinearLayout parent, TextView activeAssistant, CopyTextProvider copyProvider) {
        LinearLayout bubble = messageRenderer.embeddedProductBubble();
        enableCopyProvider(bubble, copyProvider);
        if (activeAssistant != null && activeAssistant.getParent() instanceof LinearLayout) {
            LinearLayout oldParent = (LinearLayout) activeAssistant.getParent();
            int index = oldParent.indexOfChild(activeAssistant);
            oldParent.removeView(activeAssistant);
            activeAssistant.setBackground(new ColorDrawable(Color.TRANSPARENT));
            activeAssistant.setPadding(0, 0, 0, dp(6));
            activeAssistant.setMaxWidth(Integer.MAX_VALUE);
            bubble.addView(activeAssistant, new LinearLayout.LayoutParams(-1, -2));
            if (index >= 0) {
                oldParent.addView(bubble, index);
            } else {
                oldParent.addView(bubble);
            }
        } else if (parent != null) {
            parent.addView(bubble);
        }
        return bubble;
    }

    TextView assistantBubbleText(String text) {
        TextView view = new TextView(activity);
        view.setText(text == null ? "" : text);
        view.setTextSize(15);
        view.setLineSpacing(4, 1);
        view.setPadding(0, 0, 0, dp(6));
        view.setTextColor(Color.rgb(24, 30, 37));
        view.setLinksClickable(true);
        return view;
    }

    void addAssistantMarkdownText(LinearLayout bubble, String markdown) {
        TextView textView = assistantBubbleText("");
        enableCopy(textView, markdown);
        MarkdownRenderer.setMarkdown(textView, sanitizeAgentMarkdown(markdown).visibleMarkdown);
        bubble.addView(textView, new LinearLayout.LayoutParams(-1, -2));
    }

    void bindFinishedAssistantCopy(TextView activeAssistant, LinearLayout activeAssistantMessageBubble, String markdown) {
        if (activeAssistant != null) {
            enableCopy(activeAssistant, markdown);
        }
        if (activeAssistantMessageBubble != null) {
            enableCopy(activeAssistantMessageBubble, markdown);
        }
    }

    void renderFollowups(JSONArray questions, LinearLayout parent, BooleanSupplier trackActiveView) {
        if (questions == null || questions.length() == 0 || parent == null) {
            return;
        }
        if (trackActiveView.getAsBoolean() && activeFollowupsView != null && activeFollowupsView.getParent() == parent) {
            parent.removeView(activeFollowupsView);
        }
        View wrap = messageRenderer.followupsView(questions, onFollowupSelected);
        if (wrap == null) {
            return;
        }
        parent.addView(wrap, new LinearLayout.LayoutParams(-1, -2));
        if (trackActiveView.getAsBoolean()) {
            activeFollowupsView = wrap;
        }
        scrollBottom.run();
    }

    static RenderedMarkdown sanitizeAgentMarkdown(String raw) {
        String value = raw == null ? "" : raw;
        JSONArray toolCalls = new JSONArray();
        JSONArray itemIds = new JSONArray();
        value = stripTaggedBlock(value, "tool_call", toolCalls);
        value = stripTaggedBlock(value, "tool_response", toolCalls);
        value = stripTaggedBlock(value, "think", null);
        value = extractItemRefs(value, itemIds);
        return new RenderedMarkdown(value.trim(), toolCalls, itemIds);
    }

    private static String extractItemRefs(String value, JSONArray itemIds) {
        Pattern pattern = Pattern.compile("\\s*[。\\.，,；;：:、]?\\s*<item>([^<]+)</item>\\s*[。\\.，,；;：:、]?\\s*");
        Matcher matcher = pattern.matcher(value == null ? "" : value);
        StringBuffer buffer = new StringBuffer();
        while (matcher.find()) {
            String productId = matcher.group(1).trim();
            if (!productId.isEmpty()) {
                itemIds.put(productId);
            }
            matcher.appendReplacement(buffer, " ");
        }
        matcher.appendTail(buffer);
        return buffer.toString()
                .replaceAll("[ \\t]+\\n", "\n")
                .replaceAll("\\n[ \\t]+", "\n")
                .replaceAll("[ \\t]{2,}", " ");
    }

    private static String stripTaggedBlock(String value, String tag, JSONArray captures) {
        String open = "<" + tag + ">";
        String close = "</" + tag + ">";
        String result = value == null ? "" : value;
        while (true) {
            int start = result.indexOf(open);
            if (start < 0) {
                return result;
            }
            int end = result.indexOf(close, start + open.length());
            if (end < 0) {
                return result.substring(0, start);
            }
            String body = result.substring(start + open.length(), end).trim();
            if (captures != null && !body.isEmpty()) {
                captures.put(body);
            }
            result = result.substring(0, start) + result.substring(end + close.length());
        }
    }

    static JSONArray jsonArray(String value) {
        try {
            return value == null || value.isEmpty() ? new JSONArray() : new JSONArray(value);
        } catch (Exception ignored) {
            return new JSONArray();
        }
    }

    TextView addBubbleTo(String text, boolean right, LinearLayout parent) {
        if (!right && containsMarkdownTable(text)) {
            return addMarkdownPartsBubbleTo(text, parent);
        }
        TextView bubble = new TextView(activity);
        if (right) {
            bubble.setText(text);
        } else {
            MarkdownRenderer.setMarkdown(bubble, sanitizeAgentMarkdown(text).visibleMarkdown);
        }
        bubble.setTextSize(15);
        bubble.setLineSpacing(4, 1);
        bubble.setPadding(dp(12), dp(9), dp(12), dp(9));
        bubble.setTextColor(right ? Color.WHITE : Color.rgb(24, 30, 37));
        bubble.setBackground(rounded(right ? Color.rgb(20, 20, 20) : Color.WHITE, dp(16)));
        bubble.setMaxWidth((int) (activity.getResources().getDisplayMetrics().widthPixels * 0.74f));
        bubble.setLinksClickable(true);
        enableCopy(bubble, text);
        LinearLayout.LayoutParams params = new LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT);
        params.gravity = right ? Gravity.RIGHT : Gravity.LEFT;
        params.setMargins(0, dp(6), 0, dp(6));
        parent.addView(bubble, params);
        scrollBottom.run();
        return bubble;
    }

    TextView addMarkdownPartsBubbleTo(String text, LinearLayout parent) {
        TextView firstText = markdownRenderer.addPartsBubbleTo(text, parent);
        scrollBottom.run();
        return firstText;
    }

    void addMarkdownTableToBubble(LinearLayout bubble, String markdown) {
        markdownRenderer.addTableToBubble(bubble, markdown);
    }

    void addMarkdownPartsToBubble(LinearLayout bubble, String markdown) {
        markdownRenderer.addPartsToBubble(bubble, markdown);
    }

    List<ChatMarkdownRenderer.Part> splitMarkdownParts(String markdown) {
        return markdownRenderer.splitParts(markdown);
    }

    interface CopyTextProvider {
        String copyText();
    }

    boolean containsMarkdownTable(String text) {
        return markdownRenderer.containsTable(text);
    }

    int findMarkdownTableStart(String markdown) {
        return markdownRenderer.findTableStart(markdown);
    }

    void enableCopy(View view, String text) {
        enableCopyProvider(view, () -> text == null ? "" : text);
    }

    void enableCopyProvider(View view, CopyTextProvider provider) {
        if (view == null) {
            return;
        }
        view.setOnLongClickListener(v -> {
            copyToClipboard(provider == null ? "" : provider.copyText());
            return true;
        });
    }

    private void copyToClipboard(String text) {
        ClipboardManager manager = (ClipboardManager) activity.getSystemService(Context.CLIPBOARD_SERVICE);
        if (manager != null) {
            manager.setPrimaryClip(ClipData.newPlainText("聊天内容", text == null ? "" : text));
            toast.accept("已复制");
        }
    }

    void addChatSystemLine(String text, LinearLayout parent) {
        TextView view = muted(text);
        view.setGravity(Gravity.CENTER);
        parent.addView(view, new LinearLayout.LayoutParams(-1, -2));
        scrollBottom.run();
    }

    private static final class HistoricalMessageRenderContext {
        final LinearLayout parent;
        final ScrollView scrollView;
        final String copyMarkdown;
        final Set<String> renderedProductIds = new HashSet<>();
        LinearLayout bubble;

        HistoricalMessageRenderContext(LinearLayout parent, ScrollView scrollView, String copyMarkdown) {
            this.parent = parent;
            this.scrollView = scrollView;
            this.copyMarkdown = copyMarkdown == null ? "" : copyMarkdown;
        }
    }

    static final class RenderedMarkdown {
        final String visibleMarkdown;
        final JSONArray toolCalls;
        final JSONArray itemIds;

        RenderedMarkdown(String visibleMarkdown, JSONArray toolCalls, JSONArray itemIds) {
            this.visibleMarkdown = visibleMarkdown == null ? "" : visibleMarkdown;
            this.toolCalls = toolCalls == null ? new JSONArray() : toolCalls;
            this.itemIds = itemIds == null ? new JSONArray() : itemIds;
        }
    }

    private int dp(int value) {
        return ShopUi.dp(activity, value);
    }

    private TextView muted(String text) {
        return ShopUi.muted(activity, text);
    }
}
