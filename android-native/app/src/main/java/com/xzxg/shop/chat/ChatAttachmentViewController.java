package com.xzxg.shop.chat;

import static com.xzxg.shop.ui.ShopUi.rounded;

import com.xzxg.shop.chat.ChatAttachmentController.PendingAttachment;
import com.xzxg.shop.network.ApiClient;
import com.xzxg.shop.storage.SessionStore;
import com.xzxg.shop.ui.ShopUi;

import android.app.Activity;
import android.content.ActivityNotFoundException;
import android.content.ContentValues;
import android.content.Intent;
import android.graphics.Bitmap;
import android.graphics.BitmapFactory;
import android.graphics.Color;
import android.net.Uri;
import android.os.Build;
import android.provider.MediaStore;
import android.view.Gravity;
import android.view.View;
import android.view.ViewGroup;
import android.widget.Button;
import android.widget.FrameLayout;
import android.widget.HorizontalScrollView;
import android.widget.ImageView;
import android.widget.LinearLayout;
import android.widget.ProgressBar;
import android.widget.TextView;

import org.json.JSONArray;
import org.json.JSONObject;

import java.io.InputStream;
import java.net.HttpURLConnection;
import java.net.URL;
import java.util.List;
import java.util.function.BiConsumer;
import java.util.function.Consumer;
import java.util.function.Supplier;

final class ChatAttachmentViewController {
    private static final int REQUEST_PICK_IMAGE = 3101;
    private static final int REQUEST_PICK_FILE = 3102;
    private static final int REQUEST_TAKE_PHOTO = 3104;

    private final Activity activity;
    private final ChatAttachmentController attachmentController;
    private final ApiClient api;
    private final SessionStore sessionStore;
    private final Supplier<List<PendingAttachment>> pendingAttachments;
    private final Runnable hideKeyboard;
    private final Runnable onPendingAttachmentsChanged;
    private final Consumer<String> showToast;
    private final BiConsumer<View, String> bindCopy;
    private LinearLayout attachmentBufferView;
    private LinearLayout attachmentPanelView;
    private Uri pendingCameraUri;

    ChatAttachmentViewController(Activity activity, ChatAttachmentController attachmentController,
                                 ApiClient api, SessionStore sessionStore,
                                 Supplier<List<PendingAttachment>> pendingAttachments,
                                 Runnable hideKeyboard, Runnable onPendingAttachmentsChanged,
                                 Consumer<String> showToast, BiConsumer<View, String> bindCopy) {
        this.activity = activity;
        this.attachmentController = attachmentController;
        this.api = api;
        this.sessionStore = sessionStore;
        this.pendingAttachments = pendingAttachments;
        this.hideKeyboard = hideKeyboard;
        this.onPendingAttachmentsChanged = onPendingAttachmentsChanged;
        this.showToast = showToast;
        this.bindCopy = bindCopy;
    }

    static final class UploadingMessageViewState {
        private final LinearLayout container;
        private final TextView statusText;

        private UploadingMessageViewState(LinearLayout container, TextView statusText) {
            this.container = container;
            this.statusText = statusText;
        }
    }

    void attachComposerViews(LinearLayout composerOuter) {
        attachmentBufferView = new LinearLayout(activity);
        attachmentBufferView.setOrientation(LinearLayout.HORIZONTAL);
        attachmentBufferView.setVisibility(View.GONE);
        composerOuter.addView(attachmentBufferView, new LinearLayout.LayoutParams(-1, dp(92)));

        attachmentPanelView = new LinearLayout(activity);
        attachmentPanelView.setOrientation(LinearLayout.HORIZONTAL);
        attachmentPanelView.setPadding(dp(2), dp(4), dp(2), dp(8));
        attachmentPanelView.setVisibility(View.GONE);
        composerOuter.addView(attachmentPanelView, new LinearLayout.LayoutParams(-1, dp(82)));
    }

    void addComposerButton(LinearLayout bar) {
        Button addButton = ShopUi.transparentIconButton(activity, "+");
        addButton.setTextSize(24);
        addButton.setOnClickListener(v -> toggleAttachmentPanel());
        bar.addView(addButton, new LinearLayout.LayoutParams(dp(40), dp(52)));
    }

    void renderComposerAttachments() {
        renderAttachmentPanel();
        renderAttachmentBuffer();
    }

    static String defaultAttachmentPrompt(List<PendingAttachment> attachments) {
        if (attachments == null || attachments.isEmpty()) {
            return "";
        }
        int imageCount = 0;
        int fileCount = 0;
        for (PendingAttachment attachment : attachments) {
            if (attachment != null && "image".equals(attachment.type)) {
                imageCount++;
            } else {
                fileCount++;
            }
        }
        if (imageCount > 0 && fileCount == 0) {
            return "帮我看看这张图片";
        }
        if (imageCount == 0 && fileCount > 0) {
            return "请根据这个附件帮我分析";
        }
        return "请根据这些附件帮我分析";
    }

    static boolean isSupportedAgentAttachment(PendingAttachment attachment) {
        if (attachment == null) {
            return false;
        }
        if ("image".equals(attachment.type)) {
            return true;
        }
        String mime = attachment.mimeType == null ? "" : attachment.mimeType.toLowerCase();
        String name = attachment.name == null ? "" : attachment.name.toLowerCase();
        return "application/pdf".equals(mime) || name.endsWith(".pdf");
    }

    private void toggleAttachmentPanel() {
        if (attachmentPanelView == null) {
            return;
        }
        boolean show = attachmentPanelView.getVisibility() != View.VISIBLE;
        attachmentPanelView.setVisibility(show ? View.VISIBLE : View.GONE);
        if (show) {
            hideKeyboard.run();
        }
    }

    void hideAttachmentPanel() {
        if (attachmentPanelView != null) {
            attachmentPanelView.setVisibility(View.GONE);
        }
    }

    private void renderAttachmentPanel() {
        if (attachmentPanelView == null) {
            return;
        }
        attachmentPanelView.removeAllViews();
        attachmentPanelView.addView(attachmentEntry("拍照", "相机", v -> takePhoto()), new LinearLayout.LayoutParams(dp(86), dp(70)));
        LinearLayout.LayoutParams imageParams = new LinearLayout.LayoutParams(dp(86), dp(70));
        imageParams.leftMargin = dp(10);
        attachmentPanelView.addView(attachmentEntry("相册", "图片", v -> pickImage()), imageParams);
        LinearLayout.LayoutParams fileParams = new LinearLayout.LayoutParams(dp(86), dp(70));
        fileParams.leftMargin = dp(10);
        attachmentPanelView.addView(attachmentEntry("文件", "文档", v -> pickFile()), fileParams);
    }

    private View attachmentEntry(String title, String subtitle, View.OnClickListener listener) {
        LinearLayout entry = new LinearLayout(activity);
        entry.setOrientation(LinearLayout.VERTICAL);
        entry.setGravity(Gravity.CENTER);
        entry.setBackground(rounded(Color.WHITE, dp(14)));
        entry.setOnClickListener(listener);
        TextView name = strong(title);
        name.setGravity(Gravity.CENTER);
        entry.addView(name);
        TextView sub = muted(subtitle);
        sub.setGravity(Gravity.CENTER);
        entry.addView(sub);
        return entry;
    }

    void renderAttachmentBuffer() {
        if (attachmentBufferView == null) {
            return;
        }
        attachmentBufferView.removeAllViews();
        List<PendingAttachment> attachments = pendingAttachments.get();
        if (attachments.isEmpty()) {
            attachmentBufferView.setVisibility(View.GONE);
            return;
        }
        attachmentBufferView.setVisibility(View.VISIBLE);
        for (PendingAttachment attachment : attachments) {
            LinearLayout.LayoutParams params = new LinearLayout.LayoutParams(dp(76), dp(76));
            params.rightMargin = dp(10);
            attachmentBufferView.addView(attachmentPreview(attachment), params);
        }
        LinearLayout.LayoutParams addParams = new LinearLayout.LayoutParams(dp(76), dp(76));
        attachmentBufferView.addView(addMoreAttachmentView(), addParams);
    }

    private View attachmentPreview(PendingAttachment attachment) {
        FrameLayout frame = new FrameLayout(activity);
        frame.setBackground(rounded(Color.WHITE, dp(12)));
        if ("image".equals(attachment.type)) {
            ImageView image = new ImageView(activity);
            image.setScaleType(ImageView.ScaleType.CENTER_CROP);
            image.setImageURI(attachment.uri);
            frame.addView(image, new FrameLayout.LayoutParams(-1, -1));
        } else {
            TextView file = muted(shortFileName(attachment.name));
            file.setGravity(Gravity.CENTER);
            file.setPadding(dp(6), 0, dp(6), 0);
            frame.addView(file, new FrameLayout.LayoutParams(-1, -1));
        }
        TextView close = new TextView(activity);
        close.setText("×");
        close.setTextSize(18);
        close.setGravity(Gravity.CENTER);
        close.setTextColor(Color.WHITE);
        close.setBackground(rounded(Color.rgb(80, 80, 80), dp(14)));
        close.setOnClickListener(v -> {
            pendingAttachments.get().remove(attachment);
            renderAttachmentBuffer();
            onPendingAttachmentsChanged.run();
        });
        FrameLayout.LayoutParams closeParams = new FrameLayout.LayoutParams(dp(28), dp(28), Gravity.RIGHT | Gravity.TOP);
        frame.addView(close, closeParams);
        return frame;
    }

    private View addMoreAttachmentView() {
        TextView add = new TextView(activity);
        add.setText("+");
        add.setTextSize(28);
        add.setGravity(Gravity.CENTER);
        add.setTextColor(Color.rgb(75, 85, 99));
        add.setBackground(rounded(Color.WHITE, dp(12)));
        add.setOnClickListener(v -> {
            hideKeyboard.run();
            if (attachmentPanelView != null) {
                attachmentPanelView.setVisibility(View.VISIBLE);
            }
        });
        return add;
    }

    private void pickImage() {
        hideAttachmentPanel();
        Intent intent;
        if (Build.VERSION.SDK_INT >= 33) {
            intent = new Intent(MediaStore.ACTION_PICK_IMAGES);
        } else {
            intent = new Intent(Intent.ACTION_PICK, MediaStore.Images.Media.EXTERNAL_CONTENT_URI);
            intent.setType("image/*");
        }
        intent.addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION);
        try {
            activity.startActivityForResult(intent, REQUEST_PICK_IMAGE);
        } catch (ActivityNotFoundException error) {
            Intent fallback = new Intent(Intent.ACTION_GET_CONTENT);
            fallback.setType("image/*");
            fallback.addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION);
            activity.startActivityForResult(fallback, REQUEST_PICK_IMAGE);
        }
    }

    private void takePhoto() {
        hideAttachmentPanel();
        Uri outputUri = createCameraImageUri();
        if (outputUri == null) {
            showToast.accept("照片保存失败");
            return;
        }
        pendingCameraUri = outputUri;
        Intent intent = new Intent(MediaStore.ACTION_IMAGE_CAPTURE);
        intent.putExtra(MediaStore.EXTRA_OUTPUT, outputUri);
        intent.addFlags(Intent.FLAG_GRANT_WRITE_URI_PERMISSION | Intent.FLAG_GRANT_READ_URI_PERMISSION);
        try {
            activity.startActivityForResult(intent, REQUEST_TAKE_PHOTO);
        } catch (ActivityNotFoundException error) {
            deletePendingCameraUri();
            showToast.accept("无法打开相机");
        }
    }

    private Uri createCameraImageUri() {
        try {
            ContentValues values = new ContentValues();
            values.put(MediaStore.Images.Media.DISPLAY_NAME, "xzxg_camera_" + System.currentTimeMillis() + ".jpg");
            values.put(MediaStore.Images.Media.MIME_TYPE, "image/jpeg");
            if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.Q) {
                values.put(MediaStore.Images.Media.RELATIVE_PATH, "Pictures/XZXGShop");
            }
            return activity.getContentResolver().insert(MediaStore.Images.Media.EXTERNAL_CONTENT_URI, values);
        } catch (Exception error) {
            return null;
        }
    }

    private void deletePendingCameraUri() {
        Uri uri = pendingCameraUri;
        pendingCameraUri = null;
        if (uri == null) {
            return;
        }
        try {
            activity.getContentResolver().delete(uri, null, null);
        } catch (Exception ignored) {
        }
    }

    private void pickFile() {
        hideAttachmentPanel();
        Intent intent = new Intent(Intent.ACTION_OPEN_DOCUMENT);
        intent.addCategory(Intent.CATEGORY_OPENABLE);
        intent.addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION | Intent.FLAG_GRANT_PERSISTABLE_URI_PERMISSION);
        intent.setType("*/*");
        intent.putExtra(Intent.EXTRA_MIME_TYPES, new String[]{
                "application/pdf"
        });
        intent.putExtra("android.provider.extra.INITIAL_URI", Uri.parse("content://com.android.externalstorage.documents/root/primary"));
        intent.putExtra("android.provider.extra.SHOW_ADVANCED", true);
        activity.startActivityForResult(intent, REQUEST_PICK_FILE);
    }

    void onActivityResult(int requestCode, int resultCode, Intent data) {
        if (requestCode == REQUEST_TAKE_PHOTO) {
            if (resultCode == Activity.RESULT_OK && pendingCameraUri != null) {
                addPendingAttachment(pendingCameraUri, true);
                pendingCameraUri = null;
            } else {
                deletePendingCameraUri();
            }
            return;
        }
        if (requestCode != REQUEST_PICK_IMAGE && requestCode != REQUEST_PICK_FILE) {
            return;
        }
        if (resultCode != Activity.RESULT_OK || data == null || data.getData() == null) {
            return;
        }
        Uri uri = data.getData();
        try {
            activity.getContentResolver().takePersistableUriPermission(uri, Intent.FLAG_GRANT_READ_URI_PERMISSION);
        } catch (Exception ignored) {
        }
        addPendingAttachment(uri, requestCode == REQUEST_PICK_IMAGE);
    }

    private void addPendingAttachment(Uri uri, boolean forceImage) {
        PendingAttachment attachment = attachmentController.fromUri(activity.getContentResolver(), uri, forceImage);
        pendingAttachments.get().add(attachment);
        renderAttachmentBuffer();
        hideAttachmentPanel();
        onPendingAttachmentsChanged.run();
    }

    private String shortFileName(String name) {
        if (name == null || name.isEmpty()) {
            return "文件";
        }
        return name.length() <= 8 ? name : name.substring(0, 6) + "…";
    }

    View addUserMessageBubble(LinearLayout chatList, String text, JSONArray attachments) {
        LinearLayout shell = new LinearLayout(activity);
        shell.setOrientation(LinearLayout.VERTICAL);
        shell.setGravity(Gravity.RIGHT);
        LinearLayout.LayoutParams shellParams = new LinearLayout.LayoutParams(-1, -2);
        shellParams.setMargins(0, dp(6), 0, dp(6));

        String safeText = text == null ? "" : text.trim();
        if (!safeText.isEmpty()) {
            LinearLayout bubble = userMessageBubbleContainer();
            TextView textView = new TextView(activity);
            textView.setText(safeText);
            textView.setTextSize(15);
            textView.setLineSpacing(4, 1);
            textView.setTextColor(Color.WHITE);
            textView.setMaxWidth((int) (activity.getResources().getDisplayMetrics().widthPixels * 0.76f) - dp(20));
            bubble.addView(textView, new LinearLayout.LayoutParams(-1, -2));
            shell.addView(bubble);
        }
        LinearLayout attachmentPanel = userAttachmentPanel();
        LinearLayout attachmentList = new LinearLayout(activity);
        attachmentList.setOrientation(attachments.length() > 1 ? LinearLayout.HORIZONTAL : LinearLayout.VERTICAL);
        for (int i = 0; i < attachments.length(); i++) {
            JSONObject attachment = attachments.optJSONObject(i);
            if (attachment == null) {
                continue;
            }
            View view = isImageAttachment(attachment) ? userImageAttachmentView(attachment) : userFileAttachmentView(attachment);
            LinearLayout.LayoutParams params = new LinearLayout.LayoutParams(attachments.length() > 1 ? dp(132) : -1, attachments.length() > 1 ? dp(132) : dp(260));
            params.setMargins(0, 0, i < attachments.length() - 1 ? dp(8) : 0, 0);
            attachmentList.addView(view, params);
        }
        if (attachments.length() > 1) {
            HorizontalScrollView scroll = new HorizontalScrollView(activity);
            scroll.setHorizontalScrollBarEnabled(false);
            scroll.addView(attachmentList);
            attachmentPanel.addView(scroll, new LinearLayout.LayoutParams(-1, -2));
        } else {
            attachmentPanel.addView(attachmentList, new LinearLayout.LayoutParams(-1, -2));
        }
        bindCopy.accept(attachmentPanel, userMessageCopyText(safeText, attachments));
        LinearLayout.LayoutParams panelParams = new LinearLayout.LayoutParams((int) (activity.getResources().getDisplayMetrics().widthPixels * 0.76f), ViewGroup.LayoutParams.WRAP_CONTENT);
        panelParams.topMargin = safeText.isEmpty() ? 0 : dp(6);
        shell.addView(attachmentPanel, panelParams);
        chatList.addView(shell, shellParams);
        return shell;
    }

    private LinearLayout userMessageBubbleContainer() {
        LinearLayout bubble = new LinearLayout(activity);
        bubble.setOrientation(LinearLayout.VERTICAL);
        bubble.setPadding(dp(10), dp(9), dp(10), dp(9));
        bubble.setBackground(rounded(Color.rgb(20, 20, 20), dp(16)));
        bubble.setLayoutParams(new LinearLayout.LayoutParams(ViewGroup.LayoutParams.WRAP_CONTENT, ViewGroup.LayoutParams.WRAP_CONTENT));
        return bubble;
    }

    private LinearLayout userAttachmentPanel() {
        LinearLayout panel = new LinearLayout(activity);
        panel.setOrientation(LinearLayout.VERTICAL);
        panel.setPadding(dp(8), dp(8), dp(8), dp(8));
        panel.setBackground(rounded(Color.WHITE, dp(14)));
        return panel;
    }

    private View userImageAttachmentView(JSONObject attachment) {
        FrameLayout frame = new FrameLayout(activity);
        frame.setBackground(rounded(Color.rgb(235, 238, 243), dp(12)));
        ImageView image = new ImageView(activity);
        image.setScaleType(ImageView.ScaleType.FIT_CENTER);
        image.setAdjustViewBounds(true);
        image.setBackgroundColor(Color.rgb(248, 250, 252));
        String imageUri = attachmentImageUri(attachment);
        if (!imageUri.isEmpty()) {
            loadAttachmentImage(image, imageUri);
        }
        frame.addView(image, new FrameLayout.LayoutParams(-1, -1));
        if (imageUri.isEmpty()) {
            TextView placeholder = muted("图片");
            placeholder.setGravity(Gravity.CENTER);
            frame.addView(placeholder, new FrameLayout.LayoutParams(-1, -1));
        }
        return frame;
    }

    private View userFileAttachmentView(JSONObject attachment) {
        LinearLayout box = new LinearLayout(activity);
        box.setOrientation(LinearLayout.VERTICAL);
        box.setGravity(Gravity.CENTER);
        box.setPadding(dp(10), dp(8), dp(10), dp(8));
        box.setBackground(rounded(Color.rgb(245, 247, 250), dp(12)));
        TextView icon = strong("文档");
        icon.setGravity(Gravity.CENTER);
        box.addView(icon, new LinearLayout.LayoutParams(-1, -2));
        TextView name = muted(shortFileName(attachmentDisplayName(attachment)));
        name.setGravity(Gravity.CENTER);
        name.setMaxLines(2);
        box.addView(name, new LinearLayout.LayoutParams(-1, -2));
        return box;
    }

    UploadingMessageViewState addUploadingUserMessageBubble(LinearLayout chatList, String text, List<PendingAttachment> attachments) {
        LinearLayout shell = new LinearLayout(activity);
        shell.setGravity(Gravity.RIGHT);
        LinearLayout.LayoutParams shellParams = new LinearLayout.LayoutParams(-1, -2);
        shellParams.setMargins(0, dp(6), 0, dp(6));
        LinearLayout bubble = userMessageBubbleContainer();
        String safeText = text == null ? "" : text.trim();
        if (!safeText.isEmpty()) {
            TextView textView = new TextView(activity);
            textView.setText(safeText);
            textView.setTextSize(15);
            textView.setTextColor(Color.WHITE);
            textView.setPadding(0, 0, 0, dp(8));
            bubble.addView(textView, new LinearLayout.LayoutParams(-1, -2));
        }
        LinearLayout previews = new LinearLayout(activity);
        previews.setOrientation(attachments != null && attachments.size() > 1 ? LinearLayout.HORIZONTAL : LinearLayout.VERTICAL);
        if (attachments != null) {
            for (int i = 0; i < attachments.size(); i++) {
                PendingAttachment attachment = attachments.get(i);
                View preview = uploadingAttachmentView(attachment);
                LinearLayout.LayoutParams params = new LinearLayout.LayoutParams(attachments.size() > 1 ? dp(104) : dp(176), attachments.size() > 1 ? dp(104) : dp(132));
                params.setMargins(0, 0, i < attachments.size() - 1 ? dp(8) : 0, 0);
                previews.addView(preview, params);
            }
        }
        if (attachments != null && attachments.size() > 1) {
            HorizontalScrollView scroll = new HorizontalScrollView(activity);
            scroll.setHorizontalScrollBarEnabled(false);
            scroll.addView(previews);
            bubble.addView(scroll, new LinearLayout.LayoutParams(-1, -2));
        } else {
            bubble.addView(previews, new LinearLayout.LayoutParams(-1, -2));
        }
        TextView statusText = new TextView(activity);
        statusText.setText("准备上传");
        statusText.setTextSize(13);
        statusText.setTextColor(Color.rgb(220, 224, 230));
        statusText.setPadding(0, dp(8), 0, 0);
        bubble.addView(statusText, new LinearLayout.LayoutParams(-1, -2));
        shell.addView(bubble);
        chatList.addView(shell, shellParams);
        return new UploadingMessageViewState(shell, statusText);
    }

    private View uploadingAttachmentView(PendingAttachment attachment) {
        FrameLayout frame = new FrameLayout(activity);
        frame.setBackground(rounded(Color.rgb(235, 238, 243), dp(12)));
        if (attachment != null && "image".equals(attachment.type)) {
            ImageView image = new ImageView(activity);
            image.setScaleType(ImageView.ScaleType.CENTER_CROP);
            image.setImageURI(attachment.uri);
            frame.addView(image, new FrameLayout.LayoutParams(-1, -1));
        } else {
            TextView file = muted(attachment == null ? "附件" : shortFileName(attachment.name));
            file.setGravity(Gravity.CENTER);
            frame.addView(file, new FrameLayout.LayoutParams(-1, -1));
        }
        View overlay = new View(activity);
        overlay.setBackgroundColor(Color.argb(96, 0, 0, 0));
        frame.addView(overlay, new FrameLayout.LayoutParams(-1, -1));
        ProgressBar progress = new ProgressBar(activity);
        FrameLayout.LayoutParams progressParams = new FrameLayout.LayoutParams(dp(34), dp(34), Gravity.CENTER);
        frame.addView(progress, progressParams);
        return frame;
    }

    void updateUploadingAttachmentState(UploadingMessageViewState state, String status) {
        if (state == null || state.statusText == null) {
            return;
        }
        state.statusText.setText(status == null || status.isEmpty() ? "正在上传" : status);
    }

    void finishUploadingUserMessageBubble(UploadingMessageViewState state) {
        if (state != null && state.container != null && state.container.getParent() instanceof ViewGroup) {
            ((ViewGroup) state.container.getParent()).removeView(state.container);
        }
    }

    void failUploadingUserMessageBubble(UploadingMessageViewState state, Throwable error) {
        if (state == null || state.statusText == null) {
            return;
        }
        state.statusText.setText("上传失败：" + readableErrorMessage(error));
        state.statusText.setTextColor(Color.rgb(255, 205, 210));
    }

    private boolean isImageAttachment(JSONObject attachment) {
        if (attachment == null) {
            return false;
        }
        String type = attachment.optString("type", "");
        String mime = attachment.optString("mime_type", attachment.optString("mimeType", ""));
        String value = (attachment.optString("url", "") + " " + attachment.optString("name", "")).toLowerCase();
        return "image".equals(type) || mime.startsWith("image/") || value.endsWith(".jpg") || value.endsWith(".jpeg") || value.endsWith(".png") || value.endsWith(".webp") || value.endsWith(".gif");
    }

    private String attachmentDisplayName(JSONObject attachment) {
        if (attachment == null) {
            return "附件";
        }
        String name = attachment.optString("name", "");
        if (!name.isEmpty()) {
            return name;
        }
        return attachment.optString("attachment_id", attachment.optString("object_key", "附件"));
    }

    private String attachmentImageUri(JSONObject attachment) {
        if (attachment == null) {
            return "";
        }
        String url = attachment.optString("url", "");
        if (!url.isEmpty()) {
            return url;
        }
        String local = attachment.optString("local_uri", "");
        if (!local.isEmpty()) {
            return local;
        }
        return attachment.optString("object_key", "");
    }

    private void loadAttachmentImage(ImageView image, String uri) {
        if (image == null || uri == null || uri.trim().isEmpty()) {
            return;
        }
        String value = uri.trim();
        if (value.startsWith("/")) {
            value = api.absoluteUrl(value);
        }
        if (value.startsWith("http://") || value.startsWith("https://")) {
            String imageUrl = value;
            new Thread(() -> {
                HttpURLConnection connection = null;
                try {
                    connection = (HttpURLConnection) new URL(imageUrl).openConnection();
                    connection.setConnectTimeout(10000);
                    connection.setReadTimeout(30000);
                    String token = sessionStore == null ? "" : sessionStore.token();
                    if (token != null && !token.isEmpty()) {
                        connection.setRequestProperty("Authorization", "Bearer " + token);
                    }
                    try (InputStream inputStream = connection.getInputStream()) {
                        Bitmap bitmap = BitmapFactory.decodeStream(inputStream);
                        if (bitmap != null) {
                            activity.runOnUiThread(() -> image.setImageBitmap(bitmap));
                        }
                    }
                } catch (Exception ignored) {
                } finally {
                    if (connection != null) {
                        connection.disconnect();
                    }
                }
            }).start();
            return;
        }
        try {
            image.setImageURI(Uri.parse(value));
        } catch (Exception ignored) {
        }
    }

    private String userMessageCopyText(String text, JSONArray attachments) {
        StringBuilder builder = new StringBuilder(text == null ? "" : text.trim());
        if (attachments != null) {
            for (int i = 0; i < attachments.length(); i++) {
                JSONObject item = attachments.optJSONObject(i);
                if (item == null) {
                    continue;
                }
                if (builder.length() > 0) {
                    builder.append('\n');
                }
                builder.append(isImageAttachment(item) ? "!["
                        : "[");
                builder.append(attachmentDisplayName(item)).append("](").append(attachmentImageUri(item)).append(")");
            }
        }
        return builder.toString();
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

    private int dp(int value) {
        return ShopUi.dp(activity, value);
    }

    private TextView strong(String text) {
        return ShopUi.strong(activity, text);
    }

    private TextView muted(String text) {
        return ShopUi.muted(activity, text);
    }
}
