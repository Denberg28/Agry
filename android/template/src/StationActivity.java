package __APP_ID__;

import android.annotation.SuppressLint;
import android.app.Activity;
import android.content.SharedPreferences;
import android.content.res.Configuration;
import android.graphics.Color;
import android.graphics.Typeface;
import android.graphics.drawable.GradientDrawable;
import android.net.Uri;
import android.os.Bundle;
import android.os.Handler;
import android.os.Looper;
import android.text.InputType;
import android.util.DisplayMetrics;
import android.util.TypedValue;
import android.view.Gravity;
import android.view.View;
import android.view.ViewGroup;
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
import java.io.InputStreamReader;
import java.net.HttpURLConnection;
import java.net.Inet4Address;
import java.net.InetAddress;
import java.net.NetworkInterface;
import java.net.URL;
import java.util.ArrayList;
import java.util.Collections;
import java.util.Enumeration;
import java.util.List;
import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;
import java.util.concurrent.Future;
import java.util.concurrent.atomic.AtomicReference;

/**
 * Dedicated touchscreen activity for Agri Drive Thru Android apps.
 * - Online Order APK auto-opens the live Cloudflare HTTPS storefront (/preorder) with zero setup screen.
 * - Kiosk / Packing / Pickup tablet APKs connect over local Booth Wi-Fi LAN to agry.exe.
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

    private SharedPreferences prefs;
    private FrameLayout rootContainer;
    private WebView webView;
    private View setupPanel;
    private LinearLayout setupCard;
    private View offlineOverlay;
    private TextView offlineDetailText;

    private EditText hubUrlInput;
    private EditText stationNameInput;
    private EditText defaultLaneInput;
    private EditText pinInput;
    private TextView setupStatusText;
    private Button scanBtn;
    private Button connectBtn;

    private String activeHubUrl = "";
    private long lastBackPressMs = 0L;
    private final Runnable autoRetryRunnable = new Runnable() {
        @Override
        public void run() {
            if (offlineOverlay != null && offlineOverlay.getVisibility() == View.VISIBLE && !activeHubUrl.isEmpty()) {
                loadStationUrl(activeHubUrl);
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

    // Android — Activity lifecycle & WebView setup
    @Override
    protected void onCreate(Bundle savedInstanceState) {
        super.onCreate(savedInstanceState);
        if (!isOrderApp()) {
            getWindow().addFlags(WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON);
        }

        prefs = getSharedPreferences(PREFS_NAME, MODE_PRIVATE);
        activeHubUrl = prefs.getString(KEY_HUB_URL, "").trim();

        // Online Order APK: skip manual HTTPS setup completely and open the live store automatically.
        if (isOrderApp() && activeHubUrl.isEmpty() && !DEFAULT_ONLINE_URL.isEmpty()) {
            activeHubUrl = normalizeHubUrl(DEFAULT_ONLINE_URL);
            prefs.edit().putString(KEY_HUB_URL, activeHubUrl).apply();
        }

        rootContainer = new FrameLayout(this);
        rootContainer.setBackgroundColor(COLOR_BG);

        webView = buildWebView();
        setupPanel = buildSetupPanel();
        offlineOverlay = buildOfflineOverlay();

        rootContainer.addView(webView, new FrameLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT));
        rootContainer.addView(offlineOverlay, new FrameLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT));
        rootContainer.addView(setupPanel, new FrameLayout.LayoutParams(
                ViewGroup.LayoutParams.MATCH_PARENT, ViewGroup.LayoutParams.MATCH_PARENT));

        setContentView(rootContainer);

        if (activeHubUrl.isEmpty()) {
            showSetupPanel(isOrderApp()
                    ? "Tap Open Store to connect automatically, or scan Booth Wi-Fi."
                    : "Pick this tablet's station role, then tap Auto-Scan Wi-Fi Hub or enter the Windows PC IP.");
        } else {
            hideSetupPanel();
            loadStationUrl(activeHubUrl);
        }
    }

    @Override
    public void onConfigurationChanged(Configuration newConfig) {
        super.onConfigurationChanged(newConfig);
        updateSetupCardWidth();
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
            public void onPageFinished(WebView view, String url) {
                super.onPageFinished(view, url);
                if (url != null && url.startsWith("http")) {
                    hideOfflineOverlay();
                }
            }

            @Override
            public void onReceivedError(WebView view, WebResourceRequest request, WebResourceError error) {
                super.onReceivedError(view, request, error);
                if (request != null && request.isForMainFrame()) {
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

        Button retryBtn = makeButton("Retry Now", COLOR_FOREST, Color.WHITE, COLOR_FOREST);
        LinearLayout.LayoutParams rLp = new LinearLayout.LayoutParams(0, dp(50), 1f);
        rLp.rightMargin = dp(10);
        retryBtn.setOnClickListener(v -> loadStationUrl(activeHubUrl));
        row.addView(retryBtn, rLp);

        Button hubBtn = makeButton(isOrderApp() ? "Change Store" : "Change Hub", COLOR_BG, COLOR_FOREST, COLOR_MINT_BORDER);
        LinearLayout.LayoutParams hLp = new LinearLayout.LayoutParams(0, dp(50), 1f);
        hubBtn.setOnClickListener(v -> showSetupPanel(isOrderApp()
                ? "Tap Open Store to open the online store, or tap Scan Booth Wi-Fi."
                : "Update Cashier Hub IP or tap Auto-Scan Wi-Fi Hub."));
        row.addView(hubBtn, hLp);

        wrap.addView(row, rowWrapLp);
        return wrap;
    }

    private void showSetupPanel(String statusMsg) {
        mainHandler.removeCallbacks(autoRetryRunnable);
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
                    ? "Update Online Store URL or tap Scan Booth Wi-Fi."
                    : "Update Station Role, Cashier Hub IP, or LAN PIN."));
        }
    }

    @Override
    public void onBackPressed() {
        if (setupPanel.getVisibility() == View.VISIBLE && !activeHubUrl.isEmpty()) {
            hideSetupPanel();
            return;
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
