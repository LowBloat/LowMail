package dev.lowbloat.lowmail;

import android.content.ActivityNotFoundException;
import android.content.Intent;
import android.net.Uri;
import android.os.Build;
import android.util.Log;
import android.webkit.RenderProcessGoneDetail;
import android.webkit.WebResourceRequest;
import android.webkit.WebResourceResponse;
import android.webkit.WebView;
import android.webkit.WebViewClient;

import androidx.annotation.RequiresApi;

import com.wails.app.WailsBridge;

import java.io.ByteArrayInputStream;
import java.nio.charset.StandardCharsets;
import java.util.HashMap;
import java.util.Map;

/**
 * Serves the interface to the WebView from the Go library, with no server,
 * and keeps every other page out of it: window.wails (PageBridge) answers
 * whatever page is loaded.
 */
final class PageClient extends WebViewClient {
    private static final String TAG = "LowMail";
    private static final String HOST = "wails.localhost";

    /** Wails' address for an app's own pages. */
    static final String ORIGIN = "https://" + HOST;

    // Go's headers do not cross to Java, only the body of an answer does.
    private static volatile String contentSecurityPolicy;

    private final MainActivity activity;
    // To run after loading, in a WebView that cannot do it before.
    private final String lateScript;

    PageClient(MainActivity activity, String lateScript) {
        this.activity = activity;
        this.lateScript = lateScript;
    }

    static void setContentSecurityPolicy(String policy) {
        contentSecurityPolicy = policy;
    }

    @Override
    public WebResourceResponse shouldInterceptRequest(WebView view, WebResourceRequest request) {
        Uri url = request.getUrl();
        if (isOurs(url)) return serve(request.getMethod(), url);
        if (request.isForMainFrame()) return answer("text/plain", 403, "Forbidden", new byte[0]);
        return null; // what the interface's policy lets in: pictures of a message
    }

    /** Links open outside, in the browser or the app for them. */
    @Override
    public boolean shouldOverrideUrlLoading(WebView view, WebResourceRequest request) {
        Uri url = request.getUrl();
        if (isOurs(url)) return false;
        String scheme = url.getScheme();
        // How the interface fills its frames.
        if (!request.isForMainFrame() && ("about".equals(scheme) || "blob".equals(scheme) || "data".equals(scheme))) {
            return false;
        }
        if (request.hasGesture() && GoRequests.canOpen(url)) {
            try {
                activity.startActivity(new Intent(Intent.ACTION_VIEW, url.normalizeScheme()));
            } catch (ActivityNotFoundException e) {
                Log.w(TAG, "No app opens this kind of link", e);
            }
        }
        return true;
    }

    @Override
    public void onPageFinished(WebView view, String url) {
        if (lateScript != null) view.evaluateJavascript(lateScript, null);
        WailsBridge.nativeOnPageFinished(url);
    }

    /**
     * Android takes the WebView's process away from an app in the background
     * when memory runs short, and by default the app goes with it. Go is
     * still running, so a new page is enough. After a crash the default holds.
     */
    @RequiresApi(Build.VERSION_CODES.O)
    @Override
    public boolean onRenderProcessGone(WebView view, RenderProcessGoneDetail detail) {
        if (detail.didCrash()) return false;
        activity.recreate();
        return true;
    }

    private static boolean isOurs(Uri url) {
        return "https".equals(url.getScheme()) && HOST.equals(url.getAuthority());
    }

    private static WebResourceResponse serve(String method, Uri url) {
        String path = url.getEncodedPath();
        if (path == null || path.isEmpty() || path.equals("/")) path = "/index.html";
        if (path.startsWith("/wails/")) return serveRuntime(method, path, url.getEncodedQuery());

        // Go answers with nothing after ten seconds of its own start: a big
        // database being updated takes longer on a slow phone.
        byte[] body = WailsBridge.nativeServeAsset(path, method, "{}");
        for (int i = 0; i < 11 && isEmpty(body) && path.equals("/index.html"); i++) {
            body = WailsBridge.nativeServeAsset(path, method, "{}");
        }
        if (isEmpty(body)) return answer("text/plain", 404, "Not Found", new byte[0]);
        return answer(WailsBridge.nativeGetAssetMimeType(path), 200, "OK", body);
    }

    /**
     * What the Wails runtime fetches, such as the data of a big event. Go's
     * status does not cross either: a failure is an empty body or one that
     * says so.
     */
    private static WebResourceResponse serveRuntime(String method, String path, String query) {
        byte[] body = WailsBridge.nativeServeAsset(query == null ? path : path + "?" + query, method, "{}");
        if (isEmpty(body)) {
            return answer("application/json", 500, "Internal Error", "{}".getBytes(StandardCharsets.UTF_8));
        }
        String start = new String(body, 0, Math.min(body.length, 20), StandardCharsets.UTF_8);
        if (start.contains("\"ok\":false")) return answer("application/json", 500, "Internal Error", body);
        return answer("application/json", 200, "OK", body);
    }

    private static boolean isEmpty(byte[] body) {
        return body == null || body.length == 0;
    }

    private static WebResourceResponse answer(String type, int status, String reason, byte[] body) {
        Map<String, String> headers = new HashMap<>();
        headers.put("Cache-Control", "no-cache");
        headers.put("X-Content-Type-Options", "nosniff");
        String policy = contentSecurityPolicy;
        if (policy != null && type.equals("text/html")) headers.put("Content-Security-Policy", policy);
        return new WebResourceResponse(type, "UTF-8", status, reason, headers, new ByteArrayInputStream(body));
    }
}
