package com.wails.app;

import android.content.ClipData;
import android.content.ClipboardManager;
import android.content.Context;
import android.content.res.Configuration;
import android.hardware.display.DisplayManager;
import android.net.Uri;
import android.os.Handler;
import android.os.Looper;
import android.util.DisplayMetrics;
import android.util.Log;
import android.view.Display;

import androidx.appcompat.app.AlertDialog;

import org.json.JSONArray;
import org.json.JSONException;
import org.json.JSONObject;

import java.io.IOException;
import java.util.Collections;
import java.util.List;

import dev.lowbloat.lowmail.Documents;
import dev.lowbloat.lowmail.GoRequests;
import dev.lowbloat.lowmail.MainActivity;

/**
 * Where Java and the Go library (libwails.so) meet.
 *
 * <p>Wails fixes the name of this class and of its members: Go implements the
 * native methods and looks the public instance methods up by name, both in
 * pkg/application (application_android.go first) of the Wails version in
 * go.mod. Compare them, and Wails' own template in
 * internal/commands/build_assets/android, when Wails is updated. Methods Go may look up for things LowMail does not use (camera,
 * sensors, speech...) are not here; Go only logs that.
 *
 * <p>There is one bridge for the life of the process. Android may end the
 * activity and make another while Go keeps running, so the bridge outlives
 * both, and Go is started once: its main would otherwise run a second time.
 */
public final class WailsBridge {
    private static final String TAG = "LowMail";

    static {
        System.loadLibrary("wails");
    }

    private static native void nativeInit(WailsBridge bridge);

    public static native void nativeOnStart();

    public static native void nativeOnResume();

    public static native void nativeOnPause();

    public static native void nativeOnStop();

    public static native void nativeOnLowMemory();

    public static native void nativeOnPageFinished(String url);

    /** The script that must run in the page before its own (window._wails). */
    public static native String nativeGetRuntimeScript();

    /** A file of the interface, or an empty array. Waits until Go is ready. */
    public static native byte[] nativeServeAsset(String path, String method, String headers);

    public static native String nativeGetAssetMimeType(String path);

    public static native String nativeHandleMessage(String message);

    /** A call from the page; returns when the Go method did. */
    public static native String nativeHandleRuntimeCall(String payload);

    private static native void nativeDialogCallback(int id, int button);

    private static native void nativeFilePickerResult(int id, String path);

    private static native void nativeFilePickerDone(int id);

    private static native void nativeMainThreadCallback(int id);

    private static WailsBridge instance;

    private final Context context;
    private final Handler main = new Handler(Looper.getMainLooper());
    private final GoRequests requests;

    // Null between two activities.
    private volatile MainActivity activity;

    // The Go side's number for the open dialog on screen, on the main thread.
    private Integer picker;

    private WailsBridge(Context context) {
        this.context = context;
        this.requests = new GoRequests(context, () -> activity);
    }

    /** The bridge, starting Go the first time. Call it on the main thread. */
    public static WailsBridge start(Context context) {
        if (instance == null) {
            instance = new WailsBridge(context.getApplicationContext());
            nativeInit(instance);
        }
        return instance;
    }

    /**
     * Makes {@code activity} the one Go talks to. {@code fresh}: Android did
     * not restore it from an earlier one, so what that one had asked the
     * person will never be answered.
     */
    public void attach(MainActivity activity, boolean fresh) {
        this.activity = activity;
        if (fresh) {
            documentsPicked(Collections.emptyList());
            requests.abandon();
        }
    }

    public void detach(MainActivity activity) {
        if (this.activity == activity) this.activity = null;
    }

    public GoRequests requests() {
        return requests;
    }

    /** The answer to {@link #showFilePicker}; empty when cancelled. */
    public void documentsPicked(List<Uri> documents) {
        if (picker == null) return;
        int id = picker;
        picker = null;
        new Thread(() -> {
            for (Uri document : documents) {
                try {
                    nativeFilePickerResult(id, Documents.copyIn(context, document).getPath());
                } catch (IOException | RuntimeException e) {
                    Log.e(TAG, "A chosen file could not be read", e);
                }
            }
            nativeFilePickerDone(id);
        }).start();
    }

    // The methods Go calls, from any of its threads.

    public void executeJavaScript(String script) {
        main.post(() -> {
            MainActivity shown = activity;
            if (shown != null) shown.page().evaluateJavascript(script, null);
        });
    }

    /**
     * LowMail's own requests (internal/android). Wails exports one call that
     * hands a string to Java and returns one, for its secure storage. LowMail
     * keeps its passwords itself, so the requests travel by that call.
     */
    public String secureGet(String request) {
        return requests.answer(request);
    }

    /** Wails' own way to open a link, which does not hear when it fails. */
    public void openURL(String address) {
        try {
            requests.open(address);
        } catch (RuntimeException e) {
            Log.w(TAG, "A link was not opened", e);
        }
    }

    public boolean isMainThread() {
        return Looper.myLooper() == Looper.getMainLooper();
    }

    public void runOnMainThread(int id) {
        main.post(() -> nativeMainThreadCallback(id));
    }

    /** HOME of the Go side. The database is not here but in its parent: see GoRequests. */
    public String getStoragePath() {
        return context.getFilesDir().getAbsolutePath();
    }

    public boolean isDarkMode() {
        int night = context.getResources().getConfiguration().uiMode & Configuration.UI_MODE_NIGHT_MASK;
        return night == Configuration.UI_MODE_NIGHT_YES;
    }

    /** The screen's size; the insets stay out, as the page already keeps clear of the bars. */
    public String getScreenInfoJson() throws JSONException {
        Display display = context.getSystemService(DisplayManager.class).getDisplay(Display.DEFAULT_DISPLAY);
        if (display == null) return "";
        DisplayMetrics metrics = new DisplayMetrics();
        display.getRealMetrics(metrics);
        return new JSONObject()
                .put("widthPx", metrics.widthPixels)
                .put("heightPx", metrics.heightPixels)
                .put("density", metrics.density)
                .toString();
    }

    public void setClipboardText(String text) {
        context.getSystemService(ClipboardManager.class).setPrimaryClip(ClipData.newPlainText("LowMail", text));
    }

    /** Android answers only while LowMail has the focus. */
    public String getClipboardText() {
        ClipData clip = context.getSystemService(ClipboardManager.class).getPrimaryClip();
        if (clip == null || clip.getItemCount() == 0) return "";
        CharSequence text = clip.getItemAt(0).coerceToText(context);
        return text == null ? "" : text.toString();
    }

    /** An open dialog of the Go side: {"multiple": bool}. */
    public void showFilePicker(int id, String options) {
        main.post(() -> {
            MainActivity shown = activity;
            if (shown == null || picker != null) {
                nativeFilePickerDone(id);
                return;
            }
            picker = id;
            try {
                shown.pickDocuments(new JSONObject(options).optBoolean("multiple"));
            } catch (JSONException | RuntimeException e) {
                Log.e(TAG, "The file picker did not open", e);
                documentsPicked(Collections.emptyList());
            }
        });
    }

    /** A message dialog: {"title", "message", "buttons": [{"label", "isCancel", "isDefault"}]}. */
    public void showMessageDialog(int id, String options) {
        main.post(() -> {
            try {
                showMessage(id, new JSONObject(options));
            } catch (JSONException | RuntimeException e) {
                Log.e(TAG, "The message did not open", e);
                nativeDialogCallback(id, -1);
            }
        });
    }

    private void showMessage(int id, JSONObject options) throws JSONException {
        MainActivity shown = activity;
        if (shown == null) throw new IllegalStateException("LowMail is not on screen.");
        AlertDialog.Builder dialog = new AlertDialog.Builder(shown).setTitle(options.optString("title"));

        JSONArray buttons = options.optJSONArray("buttons");
        int count = buttons == null ? 0 : buttons.length();
        String[] labels = new String[count];
        int cancel = -1;
        int positive = -1;
        for (int i = 0; i < count; i++) {
            JSONObject button = buttons.getJSONObject(i);
            labels[i] = button.optString("label");
            if (button.optBoolean("isCancel")) cancel = i;
            if (button.optBoolean("isDefault")) positive = i;
        }

        // Closing the dialog without a button is its cancel button, if any.
        int dismissed = cancel;
        dialog.setOnCancelListener(d -> nativeDialogCallback(id, dismissed));

        if (count > 3) {
            // More than Android has places for: a list, which excludes a message.
            dialog.setTitle(options.optString("message"));
            dialog.setItems(labels, (d, which) -> nativeDialogCallback(id, which));
            dialog.show();
            return;
        }
        dialog.setMessage(options.optString("message"));
        if (count == 0) {
            dialog.setPositiveButton(android.R.string.ok, (d, which) -> nativeDialogCallback(id, -1));
        }
        for (int i = count - 1; i >= 0 && positive < 0; i--) {
            if (i != cancel || count == 1) positive = i;
        }
        boolean negativeUsed = cancel >= 0 && cancel != positive;
        for (int i = 0; i < count; i++) {
            int button = i;
            if (i == positive) {
                dialog.setPositiveButton(labels[i], (d, which) -> nativeDialogCallback(id, button));
            } else if (i == cancel || !negativeUsed) {
                dialog.setNegativeButton(labels[i], (d, which) -> nativeDialogCallback(id, button));
                negativeUsed = true;
            } else {
                dialog.setNeutralButton(labels[i], (d, which) -> nativeDialogCallback(id, button));
            }
        }
        dialog.show();
    }
}
