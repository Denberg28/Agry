package __APP_ID__;

import android.annotation.SuppressLint;
import android.app.Activity;
import android.content.ClipData;
import android.content.ClipboardManager;
import android.content.ContentValues;
import android.content.Context;
import android.content.Intent;
import android.content.SharedPreferences;
import android.content.pm.ResolveInfo;
import android.content.res.Configuration;
import android.graphics.Color;
import android.graphics.Insets;
import android.graphics.Typeface;
import android.graphics.drawable.GradientDrawable;
import android.net.Uri;
import android.os.Build;
import android.os.Bundle;
import android.os.Environment;
import android.os.Handler;
import android.os.Looper;
import android.provider.MediaStore;
import android.text.InputType;
import android.util.Base64;
import android.util.DisplayMetrics;
import android.util.TypedValue;
import android.view.Gravity;
import android.view.View;
import android.view.ViewGroup;
import android.view.WindowInsets;
import android.view.WindowInsetsController;
import android.view.WindowManager;
import android.webkit.JavascriptInterface;
import android.webkit.WebChromeClient;
import android.webkit.WebResourceError;
import android.webkit.WebResourceRequest;
import android.webkit.WebSettings;
import android.webkit.WebView;
import android.webkit.WebViewClient;
import android.widget.Button;
import android.widget.EditText;
import android.widget.FrameLayout;
import android.widget.LinearLayout;
import android.widget.ScrollView;
import android.widget.TextView;
import android.widget.Toast;

import java.io.BufferedReader;
import java.io.ByteArrayOutputStream;
import java.io.InputStream;
import java.io.InputStreamReader;
import java.io.OutputStream;
import java.net.DatagramPacket;
import java.net.DatagramSocket;
import java.net.HttpURLConnection;
import java.net.Inet4Address;
import java.net.InetAddress;
import java.net.NetworkInterface;
import java.net.SocketTimeoutException;
import java.net.URL;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.Collections;
import java.util.Enumeration;
import java.util.List;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.Future;
import java.util.concurrent.atomic.AtomicBoolean;
import java.util.concurrent.atomic.AtomicReference;

import org.json.JSONObject;

/**
 * Dedicated touchscreen activity for Agri Drive Thru Android apps.
 * - Online Order APK auto-opens the live Cloudflare HTTPS storefront (/preorder) with zero setup screen.
 * - Kiosk / Packing / Pickup tablet APKs connect over local Booth Wi-Fi LAN to agry.exe with
 *   3-layer auto-heal discovery (saved IP -> UDP :8788 beacon -> /24 HTTP :8787 scan) across restarts.
 */
public class StationActivity extends Activity {

    // Android — Station identity & persisted preferences
    private static final String STATION_PATH = "__STATION_PATH__";
    private static final String STATION_KEY = "__STATION_KEY__";
    private static final String STATION_LABEL = "__APP_LABEL__";
    private static final String VERSION_NAME = "__VERSION_NAME__";
    private static final String DEFAULT_ONLINE_URL = "__DEFAULT_ONLINE_URL__";

    private static final String PREFS_NAME = "agri_tablet_station_prefs";
    private static final String KEY_HUB_URL = "hub_url";
    private static final String KEY_LAN_PIN = "lan_pin";
    private static final String KEY_STATION_NAME = "station_name";
    private static final String KEY_DEFAULT_LANE = "default_lane";
    private static final String DEFAULT_HUB_URL = "http://192.168.1.10:8787";
    private static final int DISCOVERY_UDP_PORT = 8788;
    private static final String DISCOVERY_MAGIC = "AGRY_DISCOVER";
    private static final String GCASH_PACKAGE = "com.globe.gcash.android";
    private static final String MAYA_PACKAGE = "com.paymaya";
    private static final String MARIBANK_PACKAGE = "ph.seabank.seabank";
    private static final long RESUME_SPLASH_IDLE_MS = 15L * 60L * 1000L;

    // Soft Sage & Eucalyptus palette matching tokens.css
    private static final int COLOR_BG = Color.parseColor("#F2F7F4");
    private static final int COLOR_SURFACE = Color.parseColor("#FFFFFF");
    private static final int COLOR_FOREST = Color.parseColor("#264638");
    private static final int COLOR_SAGE = Color.parseColor("#4A8B6E");
    private static final int COLOR_MINT_BORDER = Color.parseColor("#C8DDD1");
    private static final int COLOR_TEXT = Color.parseColor("#1D3329");
    private static final int COLOR_MUTED = Color.parseColor("#546E62");
    private static final int COLOR_DANGER = Color.parseColor("#B42318");

    private final Handler mainHandler = new Handler(Looper.getMainLooper());
    private final ExecutorService bgExecutor = Executors.newSingleThreadExecutor();
    private final AtomicBoolean discoveryRunning = new AtomicBoolean(false);

    private SharedPreferences prefs;
    private FrameLayout rootContainer;
    private WebView webView;
    private View setupPanel;
    private LinearLayout setupCard;
    private View offlineOverlay;
    private TextView offlineDetailText;
    private View launchSplashView;
    private TextView launchSplashStatusText;

    private EditText hubUrlInput;
    private EditText stationNameInput;
    private EditText defaultLaneInput;
    private EditText pinInput;
    private TextView setupStatusText;
    private Button scanBtn;
    private Button connectBtn;

    private String activeHubUrl = "";
    private long lastBackPressMs = 0L;
    private long lastPausedMs = 0L;
    private final Runnable autoRetryRunnable = new Runnable() {
        @Override
        public void run() {
            if (offlineOverlay == null || offlineOverlay.getVisibility() != View.VISIBLE) return;
            if (isOrderApp()) {
                if (!activeHubUrl.isEmpty()) {
                    loadStationUrl(activeHubUrl);
                }
            } else {
                // Booth tablets auto-heal even if the Windows PC restarted with a new DHCP IP!
                autoHealBoothConnection(true);
            }
        }
    };

    private boolean isOrderApp() {
        return "order".equals(STATION_KEY);
    }

    private String defaultStationName() {
        if (isOrderApp()) return "Online Order App";
        if ("kiosk".equals(STATION_KEY)) return "Order Kiosk 1";
        return "pickup".equals(STATION_KEY) ? "Pickup Lane 1" : "Packing 1";
    }

    private String defaultLaneForStation() {
        if (isOrderApp()) return "All";
        if ("kiosk".equals(STATION_KEY)) return "Lane 1";
        return "pickup".equals(STATION_KEY) ? "Lane 1" : "All";
    }

    // Android — Activity lifecycle, Edge-to-Edge System Bar Insets, Auto-Link & Native Splash
    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        if (!isOrderApp()) {
            getWindow().addFlags(WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON);
        }

        prefs = getSharedPreferences(PREFS_NAME, MODE_PRIVATE);
        activeHubUrl = prefs.getString(KEY_HUB_URL, "").trim();

        // Check incoming agridrivethru://open?hub=...&station=...&lane=...&pin=... deep link
        applyAutoLinkIntent(getIntent());

        // Online Order APK: skip manual HTTPS setup completely and open the live store automatically.
        if (isOrderApp() && activeHubUrl.isEmpty() && !DEFAULT_ONLINE_URL.isEmpty()) {
            activeHubUrl = normalizeHubUrl(DEFAULT_ONLINE_URL);
            prefs.edit().putString(KEY_HUB_URL, activeHubUrl).apply();
        }

        // Dark forest backdrop fills status bar + navigation bar gutters cleanly on Android 15 edge-to-edge.
        rootContainer = new FrameLayout(this);
        rootContainer.setBackgroundColor(COLOR_FOREST);
        rootContainer.setFitsSystemWindows(false);
        rootContainer.setOnApplyWindowInsetsListener((view, insets) -> {
            if (Build.VERSION.SDK_INT >= 30) {
                Insets bars = insets.getInsets(
                        WindowInsets.Type.systemBars() | WindowInsets.Type.displayCutout() | WindowInsets.Type.ime());
                view.setPadding(bars.left, bars.top, bars.right, bars.bottom);
                return WindowInsets.CONSUMED;
            } else {
                view.setPadding(
                        insets.getSystemWindowInsetLeft(),
                        insets.getSystemWindowInsetTop(),
                        insets.getSystemWindowInsetRight(),
                        insets.getSystemWindowInsetBottom());
                return insets.consumeSystemWindowInsets();
            }
        });

        webView = buildWebView();
        setupPanel = buildSetupPanel();
        offlineOverlay = buildOfflineOverlay();
        launchSplashView = buildLaunchSplashView();

        rootContainer.addView(webView, new FrameLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT));
        rootContainer.addView(offlineOverlay, new FrameLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT));
        rootContainer.addView(setupPanel, new FrameLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT));
        rootContainer.addView(launchSplashView, new FrameLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT));

        setContentView(rootContainer);
        configureSystemBarAppearance();
        rootContainer.requestApplyInsets();

        if (isOrderApp()) {
            if (!activeHubUrl.isEmpty()) {
                hideSetupPanel();
                showLaunchSplash("Opening Agri Drive Thru...");
                loadStationUrl(activeHubUrl);
            } else {
                hideLaunchSplash();
                showSetupPanel("Tap Open Store or scan Booth Wi-Fi.");
            }
        } else {
            // Booth tablets (Kiosk, Packing, Pickup): verify saved IP quickly, or auto-heal via UDP/LAN scan!
            hideSetupPanel();
            autoHealBoothConnection(false);
        }
    }

    @Override
    protected void onPause() {
        super.onPause();
        lastPausedMs = System.currentTimeMillis();
    }

    @Override
    protected void onResume() {
        super.onResume();
        long idleMs = lastPausedMs > 0 ? (System.currentTimeMillis() - lastPausedMs) : 0L;
        if (!isOrderApp() && offlineOverlay != null && offlineOverlay.getVisibility() == View.VISIBLE) {
            autoHealBoothConnection(true);
        } else if (idleMs >= RESUME_SPLASH_IDLE_MS && webView != null && setupPanel.getVisibility() != View.VISIBLE) {
            // Re-show Shopee-style launch promo splash after returning from extended idle
            webView.evaluateJavascript("window.AgriShowSplash && window.AgriShowSplash();", null);
        }
    }

    @Override
    protected void onNewIntent(Intent intent) {
        super.onNewIntent(intent);
        setIntent(intent);
        if (applyAutoLinkIntent(intent) && !activeHubUrl.isEmpty()) {
            hideSetupPanel();
            showLaunchSplash("Auto-linking station...");
            loadStationUrl(activeHubUrl);
        }
    }

    private boolean applyAutoLinkIntent(Intent intent) {
        if (intent == null || intent.getData() == null) return false;
        Uri data = intent.getData();
        String scheme = data.getScheme() == null ? "" : data.getScheme().toLowerCase();
        if (!"agridrivethru".equals(scheme)) return false;

        String rawHub = data.getQueryParameter("hub");
        String station = data.getQueryParameter("station");
        String lane = data.getQueryParameter("lane");
        String pin = data.getQueryParameter("pin");

        SharedPreferences.Editor ed = prefs.edit();
        boolean changed = false;
        if (rawHub != null && !rawHub.trim().isEmpty()) {
            String normalized = normalizeHubUrl(rawHub);
            if (!normalized.isEmpty()) {
                activeHubUrl = normalized;
                ed.putString(KEY_HUB_URL, normalized);
                changed = true;
            }
        }
        if (station != null && !station.trim().isEmpty()) {
            ed.putString(KEY_STATION_NAME, station.trim());
            changed = true;
        }
        if (lane != null && !lane.trim().isEmpty()) {
            ed.putString(KEY_DEFAULT_LANE, lane.trim());
            changed = true;
        }
        if (pin != null) {
            ed.putString(KEY_LAN_PIN, pin.trim());
            changed = true;
        }
        if (changed) {
            ed.apply();
        }
        return changed;
    }

    /**
     * 3-Layer Auto-Heal Reconnect for Booth Tablets (Kiosk / Packing / Pickup):
     * 1) Fast probe of saved IP (< 0.4s when PC IP is unchanged)
     * 2) Instant UDP :8788 discovery beacon (< 0.25s even after PC/router restart changes DHCP IP)
     * 3) Parallel /24 HTTP :8787 subnet scan fallback
     */
    private void autoHealBoothConnection(boolean fromOfflineOverlay) {
        if (!discoveryRunning.compareAndSet(false, true)) {
            return;
        }
        final String savedUrl = activeHubUrl;
        if (!fromOfflineOverlay) {
            showLaunchSplash(savedUrl.isEmpty()
                    ? "Scanning Booth Wi-Fi for Cashier PC..."
                    : "Connecting to Cashier PC...");
        } else if (offlineDetailText != null) {
            offlineDetailText.setText("Scanning Booth Wi-Fi for Cashier PC...");
        }

        bgExecutor.execute(() -> {
            String found = null;
            try {
                if (!savedUrl.isEmpty() && probeHubHealth(savedUrl, 650)) {
                    found = savedUrl;
                } else {
                    if (!fromOfflineOverlay) {
                        mainHandler.post(() -> showLaunchSplash("Finding Cashier PC on Booth Wi-Fi..."));
                    }
                    found = discoverLanHub();
                }
            } finally {
                discoveryRunning.set(false);
            }

            final String matched = found;
            mainHandler.post(() -> {
                if (matched != null && !matched.isEmpty()) {
                    boolean ipChanged = !matched.equals(activeHubUrl);
                    activeHubUrl = matched;
                    prefs.edit().putString(KEY_HUB_URL, matched).apply();
                    if (ipChanged) {
                        Toast.makeText(StationActivity.this, "Auto-connected to Cashier PC (" + matched + ")", Toast.LENGTH_SHORT).show();
                    }
                    if (!fromOfflineOverlay) {
                        showLaunchSplash("Connected — Opening " + STATION_LABEL + "...");
                    }
                    loadStationUrl(matched);
                } else if (!savedUrl.isEmpty() || fromOfflineOverlay) {
                    hideLaunchSplash();
                    showOfflineOverlay("Waiting for Cashier PC on Booth Wi-Fi...");
                } else {
                    hideLaunchSplash();
                    showSetupPanel("Cashier PC not found on Booth Wi-Fi. Start launch-agry-lan.bat on Windows, then tap Scan.");
                }
            });
        });
    }

    private View buildLaunchSplashView() {
        LinearLayout wrap = new LinearLayout(this);
        wrap.setOrientation(LinearLayout.VERTICAL);
        wrap.setGravity(Gravity.CENTER);
        wrap.setBackgroundColor(COLOR_FOREST);
        wrap.setPadding(dp(24), dp(24), dp(24), dp(24));

        TextView mark = new TextView(this);
        mark.setText("AD");
        mark.setTextColor(Color.WHITE);
        mark.setTextSize(TypedValue.COMPLEX_UNIT_SP, 28);
        mark.setTypeface(Typeface.DEFAULT_BOLD);
        mark.setGravity(Gravity.CENTER);
        mark.setBackground(roundedRect(COLOR_SAGE, Color.parseColor("#7FC4A2"), dp(2), dp(18)));
        LinearLayout.LayoutParams markLp = new LinearLayout.LayoutParams(dp(74), dp(74));
        markLp.bottomMargin = dp(16);
        wrap.addView(mark, markLp);

        TextView name = new TextView(this);
        name.setText("Agri Drive Thru");
        name.setTextColor(Color.WHITE);
        name.setTextSize(TypedValue.COMPLEX_UNIT_SP, 26);
        name.setTypeface(Typeface.DEFAULT_BOLD);
        name.setGravity(Gravity.CENTER);
        wrap.addView(name);

        TextView role = new TextView(this);
        role.setText(isOrderApp() ? "Fresh Farm-to-Car • Online Order" : (STATION_LABEL + " • Booth Station"));
        role.setTextColor(Color.parseColor("#CBE4D7"));
        role.setTextSize(TypedValue.COMPLEX_UNIT_SP, 14);
        role.setGravity(Gravity.CENTER);
        role.setPadding(0, dp(4), 0, dp(20));
        wrap.addView(role);

        launchSplashStatusText = new TextView(this);
        launchSplashStatusText.setText("Loading...");
        launchSplashStatusText.setTextColor(Color.parseColor("#E3F5EB"));
        launchSplashStatusText.setTextSize(TypedValue.COMPLEX_UNIT_SP, 13);
        launchSplashStatusText.setGravity(Gravity.CENTER);
        launchSplashStatusText.setPadding(dp(16), dp(8), dp(16), dp(8));
        launchSplashStatusText.setBackground(roundedRect(Color.parseColor("#1D382C"), Color.parseColor("#4A8B6E"), dp(1), dp(999)));
        wrap.addView(launchSplashStatusText);

        TextView ver = new TextView(this);
        ver.setText("v" + VERSION_NAME);
        ver.setTextColor(Color.parseColor("#98BFB0"));
        ver.setTextSize(TypedValue.COMPLEX_UNIT_SP, 11);
        ver.setPadding(0, dp(22), 0, 0);
        wrap.addView(ver);

        return wrap;
    }

    private void showLaunchSplash(String status) {
        if (launchSplashStatusText != null && status != null) {
            launchSplashStatusText.setText(status);
        }
        if (launchSplashView != null) {
            launchSplashView.setVisibility(View.VISIBLE);
        }
    }

    private void hideLaunchSplash() {
        if (launchSplashView != null) {
            launchSplashView.setVisibility(View.GONE);
        }
    }

    private void configureSystemBarAppearance() {
        getWindow().setStatusBarColor(COLOR_FOREST);
        getWindow().setNavigationBarColor(COLOR_FOREST);
        if (Build.VERSION.SDK_INT >= 30) {
            WindowInsetsController ctrl = getWindow().getInsetsController();
            if (ctrl != null) {
                // Keep white status/nav bar icons against our dark forest green bar gutter.
                ctrl.setSystemBarsAppearance(0,
                        WindowInsetsController.APPEARANCE_LIGHT_STATUS_BARS
                                | WindowInsetsController.APPEARANCE_LIGHT_NAVIGATION_BARS);
            }
        }
    }

    @Override
    public void onConfigurationChanged(Configuration newConfig) {
        super.onConfigurationChanged(newConfig);
        updateSetupCardWidth();
        if (rootContainer != null) {
            rootContainer.requestApplyInsets();
        }
    }

    private void updateSetupCardWidth() {
        if (setupCard == null) return;
        DisplayMetrics dm = getResources().getDisplayMetrics();
        int maxW = Math.min(Math.max(dm.widthPixels - dp(28), dp(260)), dp(520));
        ViewGroup.LayoutParams rawLp = setupCard.getLayoutParams();
        if (rawLp instanceof LinearLayout.LayoutParams) {
            LinearLayout.LayoutParams lp = (LinearLayout.LayoutParams) rawLp;
            lp.width = maxW;
            setupCard.setLayoutParams(lp);
        }
    }

    @SuppressLint({"SetJavaScriptEnabled", "AddJavascriptInterface"})
    private WebView buildWebView() {
        WebView wv = new WebView(this);
        wv.setBackgroundColor(COLOR_BG);
        WebSettings settings = wv.getSettings();
        settings.setJavaScriptEnabled(true);
        settings.setDomStorageEnabled(true);
        settings.setDatabaseEnabled(true);
        settings.setMediaPlaybackRequiresUserGesture(false);
        settings.setMixedContentMode(WebSettings.MIXED_CONTENT_ALWAYS_ALLOW);
        settings.setCacheMode(WebSettings.LOAD_DEFAULT);
        settings.setUseWideViewPort(true);
        settings.setLoadWithOverviewMode(true);
        settings.setSupportZoom(false);
        settings.setBuiltInZoomControls(false);
        settings.setDisplayZoomControls(false);

        wv.addJavascriptInterface(new TabletBridge(), "AgriTablet");
        wv.setWebChromeClient(new WebChromeClient());
        wv.setWebViewClient(new WebViewClient() {
            @Override
            public boolean shouldOverrideUrlLoading(WebView view, WebResourceRequest request) {
                if (request == null || request.getUrl() == null) return false;
                Uri uri = request.getUrl();
                String scheme = uri.getScheme() == null ? "" : uri.getScheme().toLowerCase();
                if ("http".equals(scheme) || "https".equals(scheme)) {
                    return false;
                }
                // Preserve full payment-confirm deep-link URIs (e.g. PayMongo/Maya/Xendit gcash://... token URLs)
                // so Android jumps straight to the wallet's Payment Confirm screen instead of only the app home screen!
                try {
                    Intent intent = "intent".equals(scheme)
                            ? Intent.parseUri(uri.toString(), Intent.URI_INTENT_SCHEME)
                            : new Intent(Intent.ACTION_VIEW, uri);
                    intent.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK);
                    startActivity(intent);
                    return true;
                } catch (Exception ignored) {
                    if ("gcash".equals(scheme)) {
                        launchWalletAppNow("GCASH");
                    } else if ("paymaya".equals(scheme) || "maya".equals(scheme)) {
                        launchWalletAppNow("MAYA");
                    } else if ("seabank".equals(scheme) || "maribank".equals(scheme)) {
                        launchWalletAppNow("MARIBANK");
                    }
                }
                return true;
            }

            @Override
            public void onPageFinished(WebView view, String url) {
                super.onPageFinished(view, url);
                hideLaunchSplash();
                if (url != null && url.startsWith("http")) {
                    hideOfflineOverlay();
                }
            }

            @Override
            public void onReceivedError(WebView view, WebResourceRequest request, WebResourceError error) {
                super.onReceivedError(view, request, error);
                if (request != null && request.isForMainFrame()) {
                    hideLaunchSplash();
                    CharSequence desc = error != null ? error.getDescription() : "Connection lost";
                    showOfflineOverlay((isOrderApp() ? "Cannot reach Agri Drive Thru Store (" : "Cannot reach Cashier Hub (") + activeHubUrl + "): " + desc);
                }
            }
        });
        return wv;
    }

    // Android — Native Hub setup panel (responsive Portrait & Landscape)
    private View buildSetupPanel() {
        ScrollView scroll = new ScrollView(this);
        scroll.setBackgroundColor(COLOR_BG);
        scroll.setFillViewport(true);

        LinearLayout outer = new LinearLayout(this);
        outer.setOrientation(LinearLayout.VERTICAL);
        outer.setGravity(Gravity.CENTER);
        outer.setPadding(dp(14), dp(18), dp(14), dp(18));

        setupCard = new LinearLayout(this);
        LinearLayout card = setupCard;
        card.setOrientation(LinearLayout.VERTICAL);
        card.setPadding(dp(20), dp(18), dp(20), dp(18));
        card.setBackground(roundedRect(COLOR_SURFACE, COLOR_MINT_BORDER, dp(1), dp(14)));
        DisplayMetrics dm = getResources().getDisplayMetrics();
        int initialCardW = Math.min(Math.max(dm.widthPixels - dp(28), dp(260)), dp(520));
        LinearLayout.LayoutParams cardLp = new LinearLayout.LayoutParams(
                initialCardW, ViewGroup.LayoutParams.WRAP_CONTENT);
        cardLp.gravity = Gravity.CENTER_HORIZONTAL;

        TextView badge = new TextView(this);
        badge.setText("AGRI DRIVE THRU  •  v" + VERSION_NAME);
        badge.setTextColor(COLOR_SAGE);
        badge.setTextSize(TypedValue.COMPLEX_UNIT_SP, 12);
        badge.setTypeface(Typeface.DEFAULT_BOLD);
        card.addView(badge);

        TextView title = new TextView(this);
        title.setText(isOrderApp() ? "Agri Online Order" : (STATION_LABEL + " Tablet"));
        title.setTextColor(COLOR_FOREST);
        title.setTextSize(TypedValue.COMPLEX_UNIT_SP, 24);
        title.setTypeface(Typeface.DEFAULT_BOLD);
        title.setPadding(0, dp(4), 0, dp(4));
        card.addView(title);

        TextView subtitle = new TextView(this);
        subtitle.setText(isOrderApp()
                ? "Connect to your Agri Drive Thru Online Store (HTTPS) or scan local Booth Wi-Fi to place drive-thru orders with GCash QR."
                : "Connect this tablet to your Windows Cashier PC over your Booth Wi-Fi Router (run launch-agry-lan.bat on Windows).");
        subtitle.setTextColor(COLOR_MUTED);
        subtitle.setTextSize(TypedValue.COMPLEX_UNIT_SP, 14);
        subtitle.setPadding(0, 0, 0, dp(14));
        card.addView(subtitle);

        if (!isOrderApp()) {
            TextView presetLabel = makeFieldLabel("Station Role Preset");
            card.addView(presetLabel);

            LinearLayout presetRow = new LinearLayout(this);
            presetRow.setOrientation(LinearLayout.HORIZONTAL);
            if ("pickup".equals(STATION_KEY)) {
                addPresetChip(presetRow, "Pickup Lane 1", "Lane 1", false);
                addPresetChip(presetRow, "Pickup Lane 2", "Lane 2", false);
                addPresetChip(presetRow, "Pickup Walkup", "Walk-up", true);
            } else if ("kiosk".equals(STATION_KEY)) {
                addPresetChip(presetRow, "Order Kiosk 1", "Lane 1", false);
                addPresetChip(presetRow, "Order Kiosk 2", "Lane 2", false);
                addPresetChip(presetRow, "Walk-up Kiosk", "Walk-up", true);
            } else {
                addPresetChip(presetRow, "Packing 1", "All", false);
                addPresetChip(presetRow, "Packing 2", "All", true);
            }
            card.addView(presetRow);

            TextView stationLabel = makeFieldLabel("kiosk".equals(STATION_KEY)
                    ? "Kiosk Tablet Name (Customers order here & pay at Cashier)"
                    : "Station Name (prevents double-packing)");
            stationLabel.setPadding(0, dp(12), 0, dp(6));
            card.addView(stationLabel);

            stationNameInput = makeInput(prefs.getString(KEY_STATION_NAME, defaultStationName()),
                    defaultStationName(), InputType.TYPE_CLASS_TEXT);
            card.addView(stationNameInput);

            if ("pickup".equals(STATION_KEY) || "kiosk".equals(STATION_KEY)) {
                TextView laneLabel = makeFieldLabel("kiosk".equals(STATION_KEY)
                        ? "Default Drive-Thru Lane (Lane 1 / Lane 2 / Walk-up)"
                        : "Sticky Lane Lock (Lane 1 / Lane 2 / Walk-up / All)");
                laneLabel.setPadding(0, dp(12), 0, dp(6));
                card.addView(laneLabel);

                defaultLaneInput = makeInput(prefs.getString(KEY_DEFAULT_LANE, defaultLaneForStation()),
                        "Lane 1", InputType.TYPE_CLASS_TEXT);
                card.addView(defaultLaneInput);
            }
        }

        TextView urlLabel = makeFieldLabel(isOrderApp()
                ? "Online Store URL (HTTPS) or Local Booth Wi-Fi Address"
                : "Cashier Hub Address (Static LAN IP)");
        urlLabel.setPadding(0, dp(12), 0, dp(6));
        card.addView(urlLabel);

        hubUrlInput = makeInput(
                prefs.getString(KEY_HUB_URL, isOrderApp() ? DEFAULT_ONLINE_URL : DEFAULT_HUB_URL),
                isOrderApp() ? DEFAULT_ONLINE_URL : "http://192.168.1.10:8787",
                InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_VARIATION_URI);
        card.addView(hubUrlInput);

        if (!"kiosk".equals(STATION_KEY) && !isOrderApp()) {
            TextView pinLabel = makeFieldLabel("LAN Write PIN (Optional — leave blank if not enabled)");
            pinLabel.setPadding(0, dp(12), 0, dp(6));
            card.addView(pinLabel);

            pinInput = makeInput(prefs.getString(KEY_LAN_PIN, ""),
                    "Optional 4–8 digit PIN", InputType.TYPE_CLASS_TEXT | InputType.TYPE_TEXT_VARIATION_PASSWORD);
            card.addView(pinInput);
        }

        setupStatusText = new TextView(this);
        setupStatusText.setTextColor(COLOR_MUTED);
        setupStatusText.setTextSize(TypedValue.COMPLEX_UNIT_SP, 13);
        setupStatusText.setPadding(0, dp(12), 0, dp(12));
        card.addView(setupStatusText);

        LinearLayout btnRow = new LinearLayout(this);
        btnRow.setOrientation(LinearLayout.HORIZONTAL);

        scanBtn = makeButton(isOrderApp() ? "Scan Booth Wi-Fi" : "Auto-Scan Wi-Fi Hub", COLOR_BG, COLOR_FOREST, COLOR_MINT_BORDER);
        LinearLayout.LayoutParams scanLp = new LinearLayout.LayoutParams(0, dp(52), 1f);
        scanLp.rightMargin = dp(10);
        scanBtn.setOnClickListener(v -> runWifiHubScan());
        btnRow.addView(scanBtn, scanLp);

        connectBtn = makeButton(isOrderApp() ? "Open Store" : "Connect Station", COLOR_FOREST, Color.WHITE, COLOR_FOREST);
        LinearLayout.LayoutParams connLp = new LinearLayout.LayoutParams(0, dp(52), 1f);
        connectBtn.setOnClickListener(v -> verifyAndConnect());
        btnRow.addView(connectBtn, connLp);

        card.addView(btnRow);

        outer.addView(card, cardLp);
        scroll.addView(outer);
        return scroll;
    }

    private void addPresetChip(LinearLayout row, String name, String lane, boolean isLast) {
        Button chip = makeButton(name, COLOR_BG, COLOR_FOREST, COLOR_MINT_BORDER);
        chip.setTextSize(TypedValue.COMPLEX_UNIT_SP, 13);
        LinearLayout.LayoutParams lp = new LinearLayout.LayoutParams(0, dp(44), 1f);
        if (!isLast) lp.rightMargin = dp(8);
        chip.setOnClickListener(v -> {
            if (stationNameInput != null) stationNameInput.setText(name);
            if (defaultLaneInput != null) defaultLaneInput.setText(lane);
            setSetupStatus("Preset selected: " + name + ("pickup".equals(STATION_KEY) ? " (" + lane + ")" : ""), false);
        });
        row.addView(chip, lp);
    }

    // Android — Offline retry banner
    private View buildOfflineOverlay() {
        LinearLayout wrap = new LinearLayout(this);
        wrap.setOrientation(LinearLayout.VERTICAL);
        wrap.setGravity(Gravity.CENTER);
        wrap.setBackgroundColor(Color.parseColor("#EBFFFFFF"));
        wrap.setPadding(dp(20), dp(24), dp(20), dp(24));
        wrap.setVisibility(View.GONE);

        TextView heading = new TextView(this);
        heading.setText(isOrderApp() ? "Reconnecting to Agri Drive Thru..." : "Waiting for Cashier Hub...");
        heading.setTextColor(COLOR_FOREST);
        heading.setTextSize(TypedValue.COMPLEX_UNIT_SP, 21);
        heading.setTypeface(Typeface.DEFAULT_BOLD);
        heading.setGravity(Gravity.CENTER);
        wrap.addView(heading);

        offlineDetailText = new TextView(this);
        offlineDetailText.setTextColor(COLOR_MUTED);
        offlineDetailText.setTextSize(TypedValue.COMPLEX_UNIT_SP, 14);
        offlineDetailText.setGravity(Gravity.CENTER);
        offlineDetailText.setPadding(0, dp(8), 0, dp(20));
        wrap.addView(offlineDetailText);

        LinearLayout row = new LinearLayout(this);
        row.setOrientation(LinearLayout.HORIZONTAL);
        row.setGravity(Gravity.CENTER);
        LinearLayout.LayoutParams rowWrapLp = new LinearLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.WRAP_CONTENT);

        Button retryBtn = makeButton(isOrderApp() ? "Retry" : "Scan & Reconnect", COLOR_FOREST, Color.WHITE, COLOR_FOREST);
        LinearLayout.LayoutParams rLp = new LinearLayout.LayoutParams(0, dp(50), 1f);
        rLp.rightMargin = dp(10);
        retryBtn.setOnClickListener(v -> {
            if (isOrderApp()) {
                loadStationUrl(activeHubUrl);
            } else {
                autoHealBoothConnection(true);
            }
        });
        row.addView(retryBtn, rLp);

        Button hubBtn = makeButton(isOrderApp() ? "Store Setup" : "Hub Setup", COLOR_BG, COLOR_FOREST, COLOR_MINT_BORDER);
        LinearLayout.LayoutParams hLp = new LinearLayout.LayoutParams(0, dp(50), 1f);
        hubBtn.setOnClickListener(v -> showSetupPanel(isOrderApp()
                ? "Tap Open Store or scan Booth Wi-Fi."
                : "Tap Auto-Scan or enter Cashier PC IP."));
        row.addView(hubBtn, hLp);

        wrap.addView(row, rowWrapLp);
        return wrap;
    }

    private void showSetupPanel(String statusMsg) {
        mainHandler.removeCallbacks(autoRetryRunnable);
        hideLaunchSplash();
        offlineOverlay.setVisibility(View.GONE);
        setupPanel.setVisibility(View.VISIBLE);
        updateSetupCardWidth();
        if (!activeHubUrl.isEmpty()) {
            hubUrlInput.setText(activeHubUrl);
        } else if (isOrderApp() && !DEFAULT_ONLINE_URL.isEmpty()) {
            hubUrlInput.setText(DEFAULT_ONLINE_URL);
        }
        if (stationNameInput != null) {
            stationNameInput.setText(prefs.getString(KEY_STATION_NAME, defaultStationName()));
        }
        if (defaultLaneInput != null) {
            defaultLaneInput.setText(prefs.getString(KEY_DEFAULT_LANE, defaultLaneForStation()));
        }
        if (pinInput != null) {
            pinInput.setText(prefs.getString(KEY_LAN_PIN, ""));
        }
        setSetupStatus(statusMsg, false);
    }

    private void hideSetupPanel() {
        setupPanel.setVisibility(View.GONE);
    }

    private void showOfflineOverlay(String detail) {
        offlineDetailText.setText(detail + "\nAuto-retrying every 5 seconds...");
        offlineOverlay.setVisibility(View.VISIBLE);
        mainHandler.removeCallbacks(autoRetryRunnable);
        mainHandler.postDelayed(autoRetryRunnable, 5000L);
    }

    private void hideOfflineOverlay() {
        mainHandler.removeCallbacks(autoRetryRunnable);
        offlineOverlay.setVisibility(View.GONE);
    }

    private void setSetupStatus(String message, boolean isError) {
        setupStatusText.setText(message);
        setupStatusText.setTextColor(isError ? COLOR_DANGER : COLOR_MUTED);
    }

    private void verifyAndConnect() {
        String rawInput = hubUrlInput.getText().toString().trim();
        if (rawInput.isEmpty() && isOrderApp() && !DEFAULT_ONLINE_URL.isEmpty()) {
            rawInput = DEFAULT_ONLINE_URL;
        }
        final String normalized = normalizeHubUrl(rawInput);
        final String pin = pinInput != null ? pinInput.getText().toString().trim() : "";
        final String rawStation = stationNameInput != null ? stationNameInput.getText().toString().trim() : "";
        final String stationName = rawStation.isEmpty() ? defaultStationName() : rawStation;
        final String rawLane = defaultLaneInput != null ? defaultLaneInput.getText().toString().trim() : defaultLaneForStation();
        final String defaultLane = rawLane.isEmpty() ? defaultLaneForStation() : rawLane;
        if (normalized.isEmpty()) {
            setSetupStatus(isOrderApp()
                    ? "Tap Open Store or scan local Booth Wi-Fi."
                    : "Please enter a valid Cashier Hub URL (e.g. http://192.168.1.10:8787).", true);
            return;
        }
        hubUrlInput.setText(normalized);
        if (isOrderApp()) {
            prefs.edit()
                    .putString(KEY_HUB_URL, normalized)
                    .putString(KEY_STATION_NAME, stationName)
                    .putString(KEY_DEFAULT_LANE, defaultLane)
                    .apply();
            activeHubUrl = normalized;
            hideSetupPanel();
            loadStationUrl(normalized);
            return;
        }
        connectBtn.setEnabled(false);
        scanBtn.setEnabled(false);
        setSetupStatus("Checking connection to " + normalized + "...", false);

        bgExecutor.execute(() -> {
            final boolean reachable = probeHubHealth(normalized, 3500);
            mainHandler.post(() -> {
                connectBtn.setEnabled(true);
                scanBtn.setEnabled(true);
                if (!reachable) {
                    setSetupStatus(isOrderApp()
                            ? "Could not reach " + normalized + "/api/v1/health. Check internet / store URL or connect to Booth Wi-Fi."
                            : "Could not reach " + normalized + "/api/v1/health. Confirm Windows Cashier PC is running launch-agry-lan.bat on the same Wi-Fi.", true);
                    return;
                }
                prefs.edit()
                        .putString(KEY_HUB_URL, normalized)
                        .putString(KEY_LAN_PIN, pin)
                        .putString(KEY_STATION_NAME, stationName)
                        .putString(KEY_DEFAULT_LANE, defaultLane)
                        .apply();
                activeHubUrl = normalized;
                hideSetupPanel();
                loadStationUrl(normalized);
            });
        });
    }

    private void loadStationUrl(String hubUrl) {
        String target = normalizeHubUrl(hubUrl) + STATION_PATH;
        hideOfflineOverlay();
        webView.loadUrl(target);
    }

    // Android — Wi-Fi LAN auto-discovery (subnet :8787/api/v1/health)
    private void runWifiHubScan() {
        scanBtn.setEnabled(false);
        connectBtn.setEnabled(false);
        setSetupStatus("Scanning local Wi-Fi network for Agri Drive Thru Cashier Hub (:8787)...", false);

        bgExecutor.execute(() -> {
            final String found = discoverLanHub();
            mainHandler.post(() -> {
                scanBtn.setEnabled(true);
                connectBtn.setEnabled(true);
                if (found != null) {
                    hubUrlInput.setText(found);
                    setSetupStatus(isOrderApp()
                            ? "Found Booth Store at " + found + ". Tap Open Store."
                            : "Found Cashier Hub at " + found + ". Tap Connect Station.", false);
                } else {
                    setSetupStatus("No Cashier Hub detected on port 8787. Confirm launch-agry-lan.bat is running and enter the address manually.", true);
                }
            });
        });
    }

    private String discoverLanHub() {
        // Layer 1: Instant UDP :8788 beacon (< 250ms, works immediately even if PC got a new DHCP IP)
        String viaUdp = discoverViaUdpBeacon();
        if (viaUdp != null && !viaUdp.isEmpty()) {
            return viaUdp;
        }
        // Layer 2: Fast check of common booth static IP
        if (probeHubHealth(DEFAULT_HUB_URL, 450)) {
            return DEFAULT_HUB_URL;
        }
        // Layer 3: Parallel /24 HTTP :8787 subnet scan fallback
        String prefix = detectIpv4SubnetPrefix();
        if (prefix == null) {
            return null;
        }
        ExecutorService pool = Executors.newFixedThreadPool(24);
        AtomicReference<String> match = new AtomicReference<>(null);
        List<Future<?>> tasks = new ArrayList<>(254);
        for (int host = 1; host <= 254; host++) {
            final String candidate = "http://" + prefix + host + ":8787";
            tasks.add(pool.submit(() -> {
                if (match.get() != null) return;
                if (probeHubHealth(candidate, 450)) {
                    match.compareAndSet(null, candidate);
                }
            }));
        }
        for (Future<?> f : tasks) {
            try {
                f.get();
            } catch (Exception ignored) {
            }
            if (match.get() != null) break;
        }
        pool.shutdownNow();
        return match.get();
    }

    private String discoverViaUdpBeacon() {
        DatagramSocket socket = null;
        try {
            socket = new DatagramSocket();
            socket.setBroadcast(true);
            socket.setSoTimeout(350);
            byte[] probe = DISCOVERY_MAGIC.getBytes(StandardCharsets.UTF_8);

            List<String> targets = new ArrayList<>(2);
            String prefix = detectIpv4SubnetPrefix();
            if (prefix != null) {
                targets.add(prefix + "255");
            }
            targets.add("255.255.255.255");

            byte[] recvBuf = new byte[512];
            for (int attempt = 0; attempt < 2; attempt++) {
                for (String target : targets) {
                    try {
                        InetAddress addr = InetAddress.getByName(target);
                        socket.send(new DatagramPacket(probe, probe.length, addr, DISCOVERY_UDP_PORT));
                    } catch (Exception ignored) {
                    }
                }
                try {
                    DatagramPacket pkt = new DatagramPacket(recvBuf, recvBuf.length);
                    socket.receive(pkt);
                    String body = new String(pkt.getData(), pkt.getOffset(), pkt.getLength(), StandardCharsets.UTF_8).trim();
                    JSONObject obj = new JSONObject(body);
                    if ("agry".equalsIgnoreCase(obj.optString("app"))) {
                        String hub = normalizeHubUrl(obj.optString("hub"));
                        if (hub.isEmpty() && pkt.getAddress() != null) {
                            int port = obj.optInt("port", 8787);
                            hub = "http://" + pkt.getAddress().getHostAddress() + ":" + port;
                        }
                        if (!hub.isEmpty() && probeHubHealth(hub, 1000)) {
                            return hub;
                        }
                    }
                } catch (SocketTimeoutException ignored) {
                } catch (Exception ignored) {
                }
            }
        } catch (Exception ignored) {
        } finally {
            if (socket != null) {
                socket.close();
            }
        }
        return null;
    }

    private String detectIpv4SubnetPrefix() {
        try {
            Enumeration<NetworkInterface> ifaces = NetworkInterface.getNetworkInterfaces();
            if (ifaces == null) return null;
            for (NetworkInterface ni : Collections.list(ifaces)) {
                if (!ni.isUp() || ni.isLoopback()) continue;
                for (InetAddress addr : Collections.list(ni.getInetAddresses())) {
                    if (addr instanceof Inet4Address && addr.isSiteLocalAddress()) {
                        String ip = addr.getHostAddress();
                        if (ip == null) continue;
                        int lastDot = ip.lastIndexOf('.');
                        if (lastDot > 0) {
                            return ip.substring(0, lastDot + 1);
                        }
                    }
                }
            }
        } catch (Exception ignored) {
        }
        return null;
    }

    private boolean probeHubHealth(String baseUrl, int timeoutMs) {
        HttpURLConnection conn = null;
        try {
            URL url = new URL(baseUrl + "/api/v1/health");
            conn = (HttpURLConnection) url.openConnection();
            conn.setConnectTimeout(timeoutMs);
            conn.setReadTimeout(timeoutMs);
            conn.setRequestMethod("GET");
            int code = conn.getResponseCode();
            if (code != 200) return false;
            try (BufferedReader reader = new BufferedReader(new InputStreamReader(conn.getInputStream()))) {
                StringBuilder sb = new StringBuilder();
                String line;
                while ((line = reader.readLine()) != null && sb.length() < 1024) {
                    sb.append(line);
                }
                String body = sb.toString();
                return body.contains("\"status\"") || body.contains("schema_version");
            }
        } catch (Exception ignored) {
            return false;
        } finally {
            if (conn != null) conn.disconnect();
        }
    }

    private String normalizeHubUrl(String raw) {
        String s = raw == null ? "" : raw.trim();
        if (s.isEmpty()) return "";
        if (!s.startsWith("http://") && !s.startsWith("https://")) {
            // For Online Order APK, default bare public hostnames (no port / not IPv4) to https://
            boolean looksLocalOrIp = s.startsWith("localhost") || s.startsWith("127.") || s.startsWith("192.168.")
                    || s.startsWith("10.") || s.startsWith("172.") || s.contains(":");
            s = (isOrderApp() && !looksLocalOrIp ? "https://" : "http://") + s;
        }
        while (s.endsWith("/")) {
            s = s.substring(0, s.length() - 1);
        }
        Uri parsed = Uri.parse(s);
        if (parsed.getHost() == null || parsed.getHost().isEmpty()) {
            return "";
        }
        return s;
    }

    // Android — JavaScript bridge (window.AgriTablet)
    private final class TabletBridge {
        @JavascriptInterface
        public String getPin() {
            return prefs.getString(KEY_LAN_PIN, "");
        }

        @JavascriptInterface
        public String getStation() {
            return STATION_KEY;
        }

        @JavascriptInterface
        public String getStationName() {
            return prefs.getString(KEY_STATION_NAME, defaultStationName());
        }

        @JavascriptInterface
        public String getDefaultLane() {
            return prefs.getString(KEY_DEFAULT_LANE, defaultLaneForStation());
        }

        @JavascriptInterface
        public String getHubUrl() {
            return activeHubUrl;
        }

        @JavascriptInterface
        public void openHubConfig() {
            mainHandler.post(() -> showSetupPanel(isOrderApp()
                    ? "Update Store URL or scan Booth Wi-Fi."
                    : "Update Station, Cashier PC IP, or PIN."));
        }

        @JavascriptInterface
        public void requestReconnect() {
            mainHandler.post(() -> {
                if (!isOrderApp()) {
                    autoHealBoothConnection(true);
                } else if (!activeHubUrl.isEmpty()) {
                    loadStationUrl(activeHubUrl);
                }
            });
        }

        @JavascriptInterface
        public void savePaymentQR(String qrSource) {
            bgExecutor.execute(() -> {
                final Uri savedUri = saveQrToGalleryUri(qrSource);
                mainHandler.post(() -> Toast.makeText(
                        StationActivity.this,
                        savedUri != null ? "Payment QR saved to Gallery (Pictures/AgriDriveThru)" : "Could not save QR — use Zoom QR & screenshot.",
                        Toast.LENGTH_LONG).show());
            });
        }

        @JavascriptInterface
        public void openGCash(String amountText, String qrSource, String noteText) {
            openWalletPayment("GCASH", "", amountText, qrSource, noteText);
        }

        @JavascriptInterface
        public void openWalletPayment(String walletCode, String checkoutUrl, String amountText, String qrSource, String noteText) {
            final String wallet = normalizeWalletCode(walletCode);
            final String label = walletDisplayName(wallet);
            final String cleanAmount = sanitizeAmountForClipboard(amountText);
            final String liveUrl = checkoutUrl == null ? "" : checkoutUrl.trim();

            mainHandler.post(() -> {
                if (!cleanAmount.isEmpty()) {
                    try {
                        ClipboardManager cm = (ClipboardManager) getSystemService(Context.CLIPBOARD_SERVICE);
                        if (cm != null) {
                            cm.setPrimaryClip(ClipData.newPlainText("Agri Drive Thru Amount", cleanAmount));
                        }
                    } catch (Exception ignored) {
                    }
                }
            });

            // Path A: Live payment gateway checkout URL (PayMongo / Maya / Xendit) —
            // opens the signed checkout page in WebView so gcash:// / paymaya:// / seabank://
            // redirects land straight on the wallet's Payment Confirm screen with exact amount locked!
            if (liveUrl.startsWith("https://") || liveUrl.startsWith("http://")) {
                mainHandler.post(() -> {
                    Toast.makeText(StationActivity.this, "Proceeding to " + label + " Payment Confirm...", Toast.LENGTH_SHORT).show();
                    if (webView != null) {
                        webView.loadUrl(liveUrl);
                    }
                });
                return;
            }

            // Path B: Free Static Merchant QR Ph mode —
            // saves QR via zero-permission MediaStore, copies exact amount, then tries direct
            // Android ACTION_SEND (image/*) into the selected wallet app (GCash / Maya / MariBank)
            // before falling back to launching the wallet directly.
            bgExecutor.execute(() -> {
                final Uri savedUri = saveQrToGalleryUri(qrSource);
                mainHandler.post(() -> {
                    String pkg = walletPackageName(wallet);
                    boolean sharedToWallet = savedUri != null && tryShareQrDirectlyToWallet(pkg, savedUri, cleanAmount, noteText);
                    if (sharedToWallet) {
                        String msg = !cleanAmount.isEmpty()
                                ? "Sent QR to " + label + " & copied PHP " + cleanAmount + " — Confirm payment!"
                                : "Sent QR to " + label + " — Confirm payment!";
                        Toast.makeText(StationActivity.this, msg, Toast.LENGTH_LONG).show();
                        return;
                    }
                    String msg = "Opening " + label + "...";
                    if (!cleanAmount.isEmpty() && savedUri != null) {
                        msg = "Copied PHP " + cleanAmount + " & saved QR — Tap QR Upload in " + label + " to Confirm!";
                    } else if (!cleanAmount.isEmpty()) {
                        msg = "Copied PHP " + cleanAmount + " — Opening " + label + "!";
                    } else if (savedUri != null) {
                        msg = "QR saved to Gallery — Tap QR Upload in " + label + " to Confirm!";
                    }
                    Toast.makeText(StationActivity.this, msg, Toast.LENGTH_LONG).show();
                    launchWalletAppNow(wallet);
                });
            });
        }
    }

    // Android — Native GCash / Maya / MariBank wallet launchers & zero-permission MediaStore QR handoff
    private String normalizeWalletCode(String raw) {
        if (raw == null) return "GCASH";
        String up = raw.trim().toUpperCase();
        if ("MAYA".equals(up) || "PAYMAYA".equals(up) || "EWALLET".equals(up)) return "MAYA";
        if ("MARIBANK".equals(up) || "SEABANK".equals(up) || "QRPH".equals(up)) return "MARIBANK";
        return "GCASH";
    }

    private String walletPackageName(String wallet) {
        if ("MAYA".equals(wallet)) return MAYA_PACKAGE;
        if ("MARIBANK".equals(wallet)) return MARIBANK_PACKAGE;
        return GCASH_PACKAGE;
    }

    private String walletDisplayName(String wallet) {
        if ("MAYA".equals(wallet)) return "Maya";
        if ("MARIBANK".equals(wallet)) return "MariBank";
        return "GCash";
    }

    private String walletSchemeUri(String wallet) {
        if ("MAYA".equals(wallet)) return "paymaya://";
        if ("MARIBANK".equals(wallet)) return "seabank://";
        return "gcash://";
    }

    private String sanitizeAmountForClipboard(String raw) {
        if (raw == null) return "";
        return raw.replaceAll("[^0-9.]", "").trim();
    }

    private boolean tryShareQrDirectlyToWallet(String pkg, Uri qrUri, String cleanAmount, String noteText) {
        if (pkg == null || pkg.isEmpty() || qrUri == null) return false;
        try {
            Intent send = new Intent(Intent.ACTION_SEND);
            send.setType("image/*");
            send.putExtra(Intent.EXTRA_STREAM, qrUri);
            if (cleanAmount != null && !cleanAmount.isEmpty()) {
                send.putExtra(Intent.EXTRA_TEXT, "Agri Drive Thru PHP " + cleanAmount + (noteText != null && !noteText.isEmpty() ? " (" + noteText + ")" : ""));
            }
            send.setPackage(pkg);
            send.addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION | Intent.FLAG_ACTIVITY_NEW_TASK);
            List<ResolveInfo> handlers = getPackageManager().queryIntentActivities(send, 0);
            if (handlers != null && !handlers.isEmpty()) {
                startActivity(send);
                return true;
            }
        } catch (Exception ignored) {
        }
        return false;
    }

    private void launchWalletAppNow(String walletCode) {
        String wallet = normalizeWalletCode(walletCode);
        String pkg = walletPackageName(wallet);
        String label = walletDisplayName(wallet);
        try {
            Intent launch = getPackageManager().getLaunchIntentForPackage(pkg);
            if (launch != null) {
                launch.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK);
                startActivity(launch);
                return;
            }
        } catch (Exception ignored) {
        }
        try {
            Intent deep = new Intent(Intent.ACTION_VIEW, Uri.parse(walletSchemeUri(wallet)));
            deep.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK);
            startActivity(deep);
            return;
        } catch (Exception ignored) {
        }
        try {
            Toast.makeText(this, label + " app not detected — opening Google Play Store.", Toast.LENGTH_LONG).show();
            Intent market = new Intent(Intent.ACTION_VIEW, Uri.parse("market://details?id=" + pkg));
            market.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK);
            startActivity(market);
        } catch (Exception ignored) {
            try {
                Intent web = new Intent(Intent.ACTION_VIEW,
                        Uri.parse("https://play.google.com/store/apps/details?id=" + pkg));
                web.addFlags(Intent.FLAG_ACTIVITY_NEW_TASK);
                startActivity(web);
            } catch (Exception ignored2) {
            }
        }
    }

    private Uri saveQrToGalleryUri(String qrSource) {
        if (qrSource == null || qrSource.trim().isEmpty()) return null;
        if (Build.VERSION.SDK_INT < 29) {
            // Android 10+ (API 29+) supports zero-permission MediaStore gallery writes.
            return null;
        }
        try {
            byte[] imageBytes = fetchOrDecodeImageBytes(qrSource.trim());
            if (imageBytes == null || imageBytes.length < 64) return null;

            String mime = "image/jpeg";
            String ext = ".jpg";
            if (qrSource.startsWith("data:image/png")) {
                mime = "image/png";
                ext = ".png";
            } else if (qrSource.startsWith("data:image/webp")) {
                mime = "image/webp";
                ext = ".webp";
            }

            ContentValues values = new ContentValues();
            values.put(MediaStore.Images.Media.DISPLAY_NAME, "AgriDriveThru-QR-" + System.currentTimeMillis() + ext);
            values.put(MediaStore.Images.Media.MIME_TYPE, mime);
            values.put(MediaStore.Images.Media.RELATIVE_PATH, Environment.DIRECTORY_PICTURES + "/AgriDriveThru");
            values.put(MediaStore.Images.Media.IS_PENDING, 1);

            Uri itemUri = getContentResolver().insert(MediaStore.Images.Media.EXTERNAL_CONTENT_URI, values);
            if (itemUri == null) return null;
            try (OutputStream out = getContentResolver().openOutputStream(itemUri)) {
                if (out == null) return null;
                out.write(imageBytes);
                out.flush();
            }
            values.clear();
            values.put(MediaStore.Images.Media.IS_PENDING, 0);
            getContentResolver().update(itemUri, values, null, null);
            return itemUri;
        } catch (Exception ignored) {
            return null;
        }
    }

    private byte[] fetchOrDecodeImageBytes(String src) {
        try {
            if (src.startsWith("data:image/")) {
                int comma = src.indexOf(',');
                if (comma < 0) return null;
                return Base64.decode(src.substring(comma + 1), Base64.DEFAULT);
            }
            String fullUrl = src;
            if (src.startsWith("/")) {
                fullUrl = normalizeHubUrl(activeHubUrl) + src;
            }
            if (!fullUrl.startsWith("http://") && !fullUrl.startsWith("https://")) {
                return null;
            }
            HttpURLConnection conn = null;
            try {
                conn = (HttpURLConnection) new URL(fullUrl).openConnection();
                conn.setConnectTimeout(4000);
                conn.setReadTimeout(4000);
                conn.setRequestMethod("GET");
                if (conn.getResponseCode() != 200) return null;
                try (InputStream in = conn.getInputStream();
                     ByteArrayOutputStream bos = new ByteArrayOutputStream()) {
                    byte[] buf = new byte[8192];
                    int n;
                    int total = 0;
                    while ((n = in.read(buf)) > 0 && total < 2 * 1024 * 1024) {
                        bos.write(buf, 0, n);
                        total += n;
                    }
                    return bos.toByteArray();
                }
            } finally {
                if (conn != null) conn.disconnect();
            }
        } catch (Exception ignored) {
            return null;
        }
    }

    @Override
    public void onBackPressed() {
        if (setupPanel.getVisibility() == View.VISIBLE && !activeHubUrl.isEmpty()) {
            hideSetupPanel();
            return;
        }
        // If customer is on a PayMongo / Maya / Xendit payment checkout page, Back returns to Agri Order cleanly
        if (webView != null && webView.canGoBack()) {
            String curUrl = webView.getUrl();
            if (curUrl != null && !activeHubUrl.isEmpty() && !curUrl.startsWith(activeHubUrl)) {
                webView.goBack();
                return;
            }
        }
        long now = System.currentTimeMillis();
        if (now - lastBackPressMs < 2000L) {
            super.onBackPressed();
        } else {
            lastBackPressMs = now;
            Toast.makeText(this, "Press Back again to exit " + STATION_LABEL, Toast.LENGTH_SHORT).show();
        }
    }

    @Override
    protected void onDestroy() {
        mainHandler.removeCallbacks(autoRetryRunnable);
        bgExecutor.shutdownNow();
        if (webView != null) {
            webView.destroy();
        }
        super.onDestroy();
    }

    // Android — Compact UI helpers
    private TextView makeFieldLabel(String text) {
        TextView tv = new TextView(this);
        tv.setText(text);
        tv.setTextColor(COLOR_TEXT);
        tv.setTextSize(TypedValue.COMPLEX_UNIT_SP, 13);
        tv.setTypeface(Typeface.DEFAULT_BOLD);
        tv.setPadding(0, 0, 0, dp(6));
        return tv;
    }

    private EditText makeInput(String value, String hint, int inputType) {
        EditText et = new EditText(this);
        et.setText(value);
        et.setHint(hint);
        et.setInputType(inputType);
        et.setSingleLine(true);
        et.setTextColor(COLOR_TEXT);
        et.setHintTextColor(COLOR_MUTED);
        et.setTextSize(TypedValue.COMPLEX_UNIT_SP, 16);
        et.setPadding(dp(14), dp(12), dp(14), dp(12));
        et.setBackground(roundedRect(COLOR_BG, COLOR_MINT_BORDER, dp(1), dp(10)));
        return et;
    }

    private Button makeButton(String label, int fill, int textColor, int borderColor) {
        Button btn = new Button(this);
        btn.setText(label);
        btn.setAllCaps(false);
        btn.setTextColor(textColor);
        btn.setTextSize(TypedValue.COMPLEX_UNIT_SP, 15);
        btn.setTypeface(Typeface.DEFAULT_BOLD);
        btn.setBackground(roundedRect(fill, borderColor, dp(1), dp(10)));
        return btn;
    }

    private GradientDrawable roundedRect(int fill, int stroke, int strokePx, int radiusPx) {
        GradientDrawable gd = new GradientDrawable();
        gd.setColor(fill);
        gd.setStroke(strokePx, stroke);
        gd.setCornerRadius(radiusPx);
        return gd;
    }

    private int dp(int value) {
        return Math.round(TypedValue.applyDimension(
                TypedValue.COMPLEX_UNIT_DIP, value, getResources().getDisplayMetrics()));
    }
}
