package dev.lowbloat.lowmail;

import android.webkit.JavascriptInterface;
import android.webkit.WebView;

import com.wails.app.WailsBridge;

import java.util.concurrent.ExecutorService;
import java.util.concurrent.Executors;

/**
 * window.wails in the page: how its Wails runtime (@wailsio/runtime, which
 * looks for these names) reaches Go. The payloads carry passwords and
 * messages, so they are never logged.
 *
 * <p>Android gives this object to every page and frame the WebView shows:
 * PageClient keeps other pages out, and the frame with a message runs no
 * scripts (its sandbox).
 */
public final class PageBridge {
    // Go blocks the calling thread until its method returns, which may be as
    // long as a mail server takes.
    private static final ExecutorService CALLS = Executors.newCachedThreadPool();

    private final WebView web;

    PageBridge(WebView web) {
        this.web = web;
    }

    /** One-way messages of the runtime, such as "wails:runtime:ready". */
    @JavascriptInterface
    public String invoke(String message) {
        return WailsBridge.nativeHandleMessage(message);
    }

    /** A call to Go; its answer goes to window._wailsAndroidCallback. */
    @JavascriptInterface
    public void invokeAsync(String id, String payload) {
        CALLS.execute(() -> {
            String response = null;
            String error = null;
            try {
                response = WailsBridge.nativeHandleRuntimeCall(payload);
            } catch (Throwable e) {
                // An answer too big for the memory left: the page must know.
                error = String.valueOf(e.getMessage());
            }
            answer(id, response, error);
        });
    }

    @JavascriptInterface
    public String platform() {
        return "android";
    }

    @JavascriptInterface
    public boolean isDebug() {
        return BuildConfig.DEBUG;
    }

    private void answer(String id, String response, String error) {
        int length = response == null ? 0 : response.length();
        StringBuilder script = new StringBuilder(length + length / 8 + 128);
        script.append("window._wailsAndroidCallback&&window._wailsAndroidCallback(");
        appendString(script, id);
        script.append(',');
        appendString(script, response);
        script.append(',');
        appendString(script, error);
        script.append(')');
        String call = script.toString();
        web.post(() -> web.evaluateJavascript(call, null));
    }

    /** Appends a JavaScript string, or null. */
    private static void appendString(StringBuilder script, String text) {
        if (text == null) {
            script.append("null");
            return;
        }
        script.append('"');
        for (int i = 0; i < text.length(); i++) {
            char c = text.charAt(i);
            if (c == '"' || c == '\\') {
                script.append('\\').append(c);
            } else if (c < ' ' || c == 0x2028 || c == 0x2029) {
                // Control characters, and two line ends only JavaScript has.
                script.append(String.format("\\u%04x", (int) c));
            } else {
                script.append(c);
            }
        }
        script.append('"');
    }
}
