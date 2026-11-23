package com.xzxg.shop.base;

import com.xzxg.shop.app.ShopApplication;
import com.xzxg.shop.network.ApiClient;
import com.xzxg.shop.storage.LocalChatStore;
import com.xzxg.shop.storage.SessionStore;
import com.xzxg.shop.ui.CartFabHelper;
import com.xzxg.shop.ui.ImageLoader;

import android.app.Activity;
import android.app.AlertDialog;
import android.content.Intent;
import com.xzxg.shop.coupon.CouponActivity;
import org.json.JSONArray;
import org.json.JSONObject;
import android.os.Build;
import android.os.Bundle;
import android.view.View;
import android.view.Window;
import android.view.WindowInsets;
import android.view.WindowManager;
import android.widget.FrameLayout;
import android.widget.Toast;

public abstract class BaseShopActivity extends Activity {
    private Toast activeBaseToast;

    // HTTP add-to-cart buttons use the same server advice as Agent tool calls.
    protected void showAddedCartSavings(JSONObject cart) {
        JSONObject savings = cart == null ? null : cart.optJSONObject("savings");
        if (savings == null || isFinishing() || isDestroyed()) return;
        if (!"ok".equals(savings.optString("status"))) {
            showToastLine("已加购，优惠暂时无法查询");
            return;
        }
        JSONArray offers = savings.optJSONArray("claimable");
        if (offers == null || offers.length() == 0) {
            JSONObject preview = savings.optJSONObject("preview");
            if (preview != null && !"0.00".equals(preview.optString("discount_amount", "0.00")))
                showToastLine("已加购，预计优惠 ¥" + preview.optString("discount_amount") + "，下单自动使用适用优惠");
            return;
        }
        StringBuilder text = new StringBuilder("发现当前购物车可用的优惠券：\n");
        for (int i = 0; i < Math.min(3, offers.length()); i++) {
            JSONObject offer = offers.optJSONObject(i);
            JSONObject coupon = offer == null ? null : offer.optJSONObject("coupon");
            if (coupon != null) text.append(coupon.optString("name", "优惠券")).append("，领取后预计再省 ¥").append(offer.optString("additional_saving", "0")).append("\n");
        }
        text.append("候选券优惠不能直接相加。领取后，下单会自动选择适用优惠。");
        new AlertDialog.Builder(this).setTitle("加购成功 · 领券更省")
            .setMessage(text.toString()).setNegativeButton("稍后再说", null)
            .setPositiveButton("去领券", (dialog, which) -> startActivity(new Intent(this, CouponActivity.class))).show();
    }

    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
    }

    protected ShopApplication shopApplication() {
        return (ShopApplication) getApplication();
    }

    protected SessionStore sessionStore() {
        return shopApplication().sessionStore();
    }

    protected LocalChatStore localChatStore() {
        return shopApplication().localChatStore();
    }

    protected ApiClient api() {
        return shopApplication().apiClient();
    }

    protected ApiClient refreshApiClient() {
        return shopApplication().refreshApiClient();
    }

    protected ImageLoader imageLoader() {
        return shopApplication().imageLoader();
    }

    protected CartFabHelper attachCartFab(FrameLayout root, int bottomMarginDp) {
        return CartFabHelper.attach(this, sessionStore(), api(), root, bottomMarginDp);
    }

    protected boolean isAuthExpiredError(Throwable error) {
        return error instanceof ApiClient.ApiException && ((ApiClient.ApiException) error).statusCode == 401;
    }

    protected void showToastLine(String text) {
        if (activeBaseToast != null) {
            activeBaseToast.cancel();
        }
        activeBaseToast = Toast.makeText(this, text, Toast.LENGTH_SHORT);
        activeBaseToast.show();
    }

    protected void configureShopSystemBars(int backgroundColor) {
        Window window = getWindow();
        window.setSoftInputMode(WindowManager.LayoutParams.SOFT_INPUT_ADJUST_RESIZE);
        boolean manualInsets = Build.VERSION.SDK_INT >= 35;
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.R) {
            window.setDecorFitsSystemWindows(!manualInsets);
        }
        window.setStatusBarColor(backgroundColor);
        window.setNavigationBarColor(backgroundColor);
        int systemUi = View.SYSTEM_UI_FLAG_LIGHT_STATUS_BAR;
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            systemUi |= View.SYSTEM_UI_FLAG_LIGHT_NAVIGATION_BAR;
        }
        window.getDecorView().setSystemUiVisibility(systemUi);
    }

    protected void bindRootSystemBarPadding(View root) {
        if (root == null || Build.VERSION.SDK_INT < 35 || Build.VERSION.SDK_INT < Build.VERSION_CODES.R) {
            return;
        }
        root.setOnApplyWindowInsetsListener((view, insets) -> {
            int safeTypes = WindowInsets.Type.systemBars() | WindowInsets.Type.displayCutout();
            android.graphics.Insets safeInsets = insets.getInsets(safeTypes);
            view.setPadding(0, Math.max(0, safeInsets.top), 0, Math.max(0, safeInsets.bottom));
            return insets;
        });
        root.post(root::requestApplyInsets);
    }
}
