package dev.lowbloat.lowmail;

import android.Manifest;
import android.annotation.SuppressLint;
import android.content.ActivityNotFoundException;
import android.content.ClipData;
import android.content.Intent;
import android.content.res.Configuration;
import android.graphics.Color;
import android.net.Uri;
import android.os.Bundle;
import android.view.View;
import android.view.ViewGroup;
import android.webkit.ValueCallback;
import android.webkit.WebChromeClient;
import android.webkit.WebSettings;
import android.webkit.WebView;

import androidx.activity.EdgeToEdge;
import androidx.activity.OnBackPressedCallback;
import androidx.activity.SystemBarStyle;
import androidx.activity.result.ActivityResult;
import androidx.activity.result.ActivityResultLauncher;
import androidx.activity.result.contract.ActivityResultContracts.RequestPermission;
import androidx.activity.result.contract.ActivityResultContracts.StartActivityForResult;
import androidx.appcompat.app.AppCompatActivity;
import androidx.core.graphics.ColorUtils;
import androidx.core.graphics.Insets;
import androidx.core.view.ViewCompat;
import androidx.core.view.WindowInsetsCompat;
import androidx.webkit.WebViewCompat;
import androidx.webkit.WebViewFeature;

import com.wails.app.WailsBridge;

import java.util.ArrayList;
import java.util.Collections;
import java.util.List;

/**
 * LowMail's only screen: a WebView with the interface, which the Go library
 * serves and answers (PageClient, PageBridge).
 */
public final class MainActivity extends AppCompatActivity {
    private WailsBridge bridge;
    private WebView web;
    private View content;
    private volatile boolean onScreen;

    // The colour behind the page now, and the one the phone's theme asks for.
    private int painted;
    private int themed;

    // What <input type="file"> of the page is waiting for.
    private ValueCallback<Uri[]> pageFiles;

    // Android keeps these questions, by their order here, when it ends the
    // activity while another app answers one.
    private final ActivityResultLauncher<Intent> pageFilesPicker =
            registerForActivityResult(new StartActivityForResult(), this::pageFilesChosen);
    private final ActivityResultLauncher<Intent> documentsPicker =
            registerForActivityResult(new StartActivityForResult(), result -> bridge.documentsPicked(chosen(result)));
    private final ActivityResultLauncher<Intent> saveTargetPicker =
            registerForActivityResult(new StartActivityForResult(), result -> {
                List<Uri> documents = chosen(result);
                bridge.requests().saveTargetChosen(documents.isEmpty() ? null : documents.get(0));
            });
    private final ActivityResultLauncher<String> notificationsPermission =
            registerForActivityResult(new RequestPermission(), granted -> bridge.requests().notificationsAnswered(granted));

    @Override
    protected void onCreate(Bundle state) {
        super.onCreate(state);
        bridge = WailsBridge.start(this);
        web = new WebView(this);
        setContentView(web);
        content = findViewById(android.R.id.content);
        themed = getColor(R.color.background);
        Integer told = bridge.requests().background();
        paint(told != null ? told : themed);
        keepClearOfBars();
        bridge.attach(this, state == null);

        getOnBackPressedDispatcher().addCallback(this, new OnBackPressedCallback(true) {
            @Override
            public void handleOnBackPressed() {
                // Leaving with Back keeps LowMail, and its page, as they are.
                if (web.canGoBack()) web.goBack();
                else moveTaskToBack(true);
            }
        });
        load();
    }

    /**
     * Edge-to-edge windows (always on from Android 15) draw the status and
     * navigation bars over the page, and the WebView does not pass those
     * insets to CSS: keep the page clear of the bars, notches and keyboard.
     */
    private void keepClearOfBars() {
        ViewCompat.setOnApplyWindowInsetsListener(content, (view, insets) -> {
            Insets bars = insets.getInsets(WindowInsetsCompat.Type.systemBars()
                    | WindowInsetsCompat.Type.displayCutout()
                    | WindowInsetsCompat.Type.ime());
            view.setPadding(bars.left, bars.top, bars.right, bars.bottom);
            return WindowInsetsCompat.CONSUMED;
        });
    }

    @SuppressLint("SetJavaScriptEnabled")
    private void load() {
        WebView.setWebContentsDebuggingEnabled(BuildConfig.DEBUG);
        WebSettings settings = web.getSettings();
        settings.setJavaScriptEnabled(true);
        settings.setDomStorageEnabled(true);
        settings.setAllowFileAccess(false);
        settings.setAllowContentAccess(false);
        settings.setMixedContentMode(WebSettings.MIXED_CONTENT_NEVER_ALLOW);

        String script = WailsBridge.nativeGetRuntimeScript();
        if (WebViewFeature.isFeatureSupported(WebViewFeature.DOCUMENT_START_SCRIPT)) {
            WebViewCompat.addDocumentStartJavaScript(web, script, Collections.singleton(PageClient.ORIGIN));
            script = null;
        }
        web.addJavascriptInterface(new PageBridge(web), "wails");
        web.setWebViewClient(new PageClient(this, script));
        web.setWebChromeClient(new WebChromeClient() {
            @Override
            public boolean onShowFileChooser(WebView view, ValueCallback<Uri[]> files, FileChooserParams params) {
                return choosePageFiles(files, params);
            }
        });
        web.loadUrl(PageClient.ORIGIN + "/");
    }

    /** For the bridge, on the main thread. */
    public WebView page() {
        return web;
    }

    boolean isOnScreen() {
        return onScreen;
    }

    /** The colour behind the page and the bars, whose icons have to stand out from it. */
    void paint(int color) {
        painted = color;
        content.setBackgroundColor(color);
        web.setBackgroundColor(color);
        boolean dark = ColorUtils.calculateLuminance(color) < 0.5;
        // The second colour is for Android 7, which has no dark navigation icons.
        SystemBarStyle bars = dark
                ? SystemBarStyle.dark(Color.TRANSPARENT)
                : SystemBarStyle.light(Color.TRANSPARENT, Color.argb(0x80, 0x1b, 0x1b, 0x1b));
        EdgeToEdge.enable(this, bars, bars);
    }

    @Override
    public void onConfigurationChanged(Configuration configuration) {
        super.onConfigurationChanged(configuration);
        // The phone's dark theme went on or off; a page with a colour of its own keeps it.
        int before = themed;
        themed = getColor(R.color.background);
        if (painted == before) paint(themed);
    }

    // Files

    private boolean choosePageFiles(ValueCallback<Uri[]> files, WebChromeClient.FileChooserParams params) {
        if (pageFiles != null) pageFiles.onReceiveValue(null);
        pageFiles = files;

        // Extensions (".asc") are not types Android knows how to filter by.
        List<String> types = new ArrayList<>();
        boolean any = false;
        for (String type : params.getAcceptTypes()) {
            if (type.contains("/")) types.add(type);
            else if (!type.isEmpty()) any = true;
        }
        Intent intent = new Intent(Intent.ACTION_GET_CONTENT)
                .addCategory(Intent.CATEGORY_OPENABLE)
                .setType(!any && types.size() == 1 ? types.get(0) : "*/*")
                .putExtra(Intent.EXTRA_ALLOW_MULTIPLE, params.getMode() == WebChromeClient.FileChooserParams.MODE_OPEN_MULTIPLE);
        if (!any && types.size() > 1) intent.putExtra(Intent.EXTRA_MIME_TYPES, types.toArray(new String[0]));
        try {
            pageFilesPicker.launch(intent);
        } catch (ActivityNotFoundException e) {
            pageFiles = null;
            return false;
        }
        return true;
    }

    private void pageFilesChosen(ActivityResult result) {
        if (pageFiles == null) return;
        List<Uri> files = chosen(result);
        pageFiles.onReceiveValue(files.isEmpty() ? null : files.toArray(new Uri[0]));
        pageFiles = null;
    }

    /** Opens Android's file picker; the answer goes to WailsBridge.documentsPicked. */
    public void pickDocuments(boolean multiple) {
        documentsPicker.launch(new Intent(Intent.ACTION_OPEN_DOCUMENT)
                .addCategory(Intent.CATEGORY_OPENABLE)
                .setType("*/*")
                .putExtra(Intent.EXTRA_ALLOW_MULTIPLE, multiple));
    }

    /** The answer goes to GoRequests.saveTargetChosen. */
    void askSaveTarget(Intent intent) {
        saveTargetPicker.launch(intent);
    }

    /** The answer goes to GoRequests.notificationsAnswered. */
    void askNotifications() {
        notificationsPermission.launch(Manifest.permission.POST_NOTIFICATIONS);
    }

    /**
     * The documents another app answered with. Only content: addresses: that
     * app could name a file of LowMail's own with any other.
     */
    private static List<Uri> chosen(ActivityResult result) {
        List<Uri> documents = new ArrayList<>();
        Intent data = result.getData();
        if (result.getResultCode() != RESULT_OK || data == null) return documents;
        ClipData clip = data.getClipData();
        if (clip == null) {
            documents.add(data.getData());
        } else {
            for (int i = 0; i < clip.getItemCount(); i++) {
                documents.add(clip.getItemAt(i).getUri());
            }
        }
        documents.removeIf(document -> document == null || !"content".equals(document.getScheme()));
        return documents;
    }

    // Lifecycle

    @Override
    protected void onStart() {
        super.onStart();
        onScreen = true;
        WailsBridge.nativeOnStart();
    }

    @Override
    protected void onResume() {
        super.onResume();
        web.onResume();
        WailsBridge.nativeOnResume();
    }

    @Override
    protected void onPause() {
        super.onPause();
        web.onPause();
        WailsBridge.nativeOnPause();
    }

    @Override
    protected void onStop() {
        super.onStop();
        onScreen = false;
        WailsBridge.nativeOnStop();
    }

    @Override
    public void onLowMemory() {
        super.onLowMemory();
        WailsBridge.nativeOnLowMemory();
    }

    @Override
    protected void onDestroy() {
        super.onDestroy();
        bridge.detach(this);
        ((ViewGroup) web.getParent()).removeView(web);
        web.destroy();
    }
}
