package dev.lowbloat.lowmail;

import android.Manifest;
import android.app.Notification;
import android.app.NotificationChannel;
import android.app.NotificationManager;
import android.app.PendingIntent;
import android.content.ActivityNotFoundException;
import android.content.Context;
import android.content.Intent;
import android.content.pm.PackageManager;
import android.graphics.Color;
import android.net.Uri;
import android.os.Build;
import android.os.Handler;
import android.os.Looper;
import android.util.Log;
import android.webkit.MimeTypeMap;

import androidx.core.app.NotificationCompat;

import org.json.JSONException;
import org.json.JSONObject;

import java.io.File;
import java.util.Arrays;
import java.util.List;
import java.util.Locale;
import java.util.TimeZone;
import java.util.concurrent.CompletableFuture;
import java.util.concurrent.ExecutionException;
import java.util.function.Supplier;

/**
 * Does for the Go side what only an Android app can: tell its folders, save a
 * document where the person chooses, open a link, notify. The other half is
 * internal/android, in Go, which describes each request.
 *
 * <p>A request is a JSON object with its name in "op". The answer is
 * {"ok": true, "found": bool, "value": string}, where "found" is false when
 * the person cancelled, or {"ok": false, "error": string}.
 */
public final class GoRequests {
    private static final String TAG = "LowMail";

    // The channel of the Tauri builds: what the person set for it still holds.
    private static final String CHANNEL = "default";

    private static final List<String> LINKS = Arrays.asList("http", "https", "mailto", "tel", "sms");

    private final Context context;
    private final Supplier<MainActivity> activity;
    private final Handler main = new Handler(Looper.getMainLooper());

    // One question to the person at a time. The answers arrive on the main thread.
    private final Object asking = new Object();
    private CompletableFuture<Uri> target;
    private CompletableFuture<Boolean> permission;

    private volatile Integer background;

    /** @param activity gives the activity there is, or null */
    public GoRequests(Context context, Supplier<MainActivity> activity) {
        this.context = context;
        this.activity = activity;
    }

    /** Runs on a thread of Go's, which waits for as long as the person takes. */
    public String answer(String request) {
        try {
            String value = run(new JSONObject(request));
            return new JSONObject().put("ok", true).put("found", value != null).put("value", value).toString();
        } catch (Exception e) {
            Log.w(TAG, "A request from Go failed", e);
            return "{\"ok\":false,\"error\":" + JSONObject.quote(String.valueOf(e.getMessage())) + "}";
        }
    }

    private String run(JSONObject request) throws Exception {
        switch (request.getString("op")) {
            case "info":
                return info();
            case "save":
                return save(request.optString("name"), request.optString("mime"), new File(request.getString("path"))) ? "" : null;
            case "open":
                open(request.getString("url"));
                return "";
            case "notify":
                notify(request.optString("title"), request.optString("body"), request.optString("tag"));
                return "";
            case "notifications":
                return Boolean.toString(notificationsAllowed());
            case "policy":
                PageClient.setContentSecurityPolicy(request.getString("policy"));
                return "";
            case "background":
                paint(Color.parseColor(request.getString("color")));
                return "";
            default:
                throw new IllegalArgumentException("Unknown request");
        }
    }

    private String info() throws JSONException {
        TimeZone zone = TimeZone.getDefault();
        return new JSONObject()
                // Where the Tauri builds kept the database and the passwords.
                .put("dataDir", context.getDataDir().getAbsolutePath())
                .put("cacheDir", context.getCacheDir().getAbsolutePath())
                .put("timeZone", zone.getID())
                .put("utcOffset", zone.getOffset(System.currentTimeMillis()) / 1000)
                .toString();
    }

    /** False when the person cancelled. */
    private boolean save(String name, String mime, File file) throws Exception {
        Intent intent = new Intent(Intent.ACTION_CREATE_DOCUMENT)
                .addCategory(Intent.CATEGORY_OPENABLE)
                .setType(typeFor(name, mime))
                .putExtra(Intent.EXTRA_TITLE, name);
        Uri document;
        synchronized (asking) {
            CompletableFuture<Uri> answer = new CompletableFuture<>();
            document = ask(answer, shown -> {
                target = answer;
                shown.askSaveTarget(intent);
            });
        }
        if (document == null) return false;
        Documents.copyOut(context, file, document);
        return true;
    }

    /**
     * Android adds an extension to a name that does not match the type, so
     * the type follows the name; what a message says it is only helps a name
     * without an extension.
     */
    private static String typeFor(String name, String mime) {
        int dot = name.lastIndexOf('.');
        if (dot < 0) return mime.isEmpty() ? "application/octet-stream" : mime;
        String extension = name.substring(dot + 1).toLowerCase(Locale.ROOT);
        String type = MimeTypeMap.getSingleton().getMimeTypeFromExtension(extension);
        return type == null ? "application/octet-stream" : type;
    }

    /** Opens a link in the browser, or in the app Android has for it. */
    public void open(String address) {
        Uri link = Uri.parse(address).normalizeScheme();
        if (!canOpen(link)) throw new IllegalArgumentException("Links of this kind are not opened");
        try {
            context.startActivity(new Intent(Intent.ACTION_VIEW, link).addFlags(Intent.FLAG_ACTIVITY_NEW_TASK));
        } catch (ActivityNotFoundException e) {
            throw new IllegalStateException("No app opens this kind of link", e);
        }
    }

    /** A link in a message must not start just any app. */
    static boolean canOpen(Uri link) {
        String scheme = link.normalizeScheme().getScheme();
        return scheme != null && LINKS.contains(scheme);
    }

    private void notify(String title, String body, String tag) {
        NotificationManager manager = context.getSystemService(NotificationManager.class);
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.O) {
            manager.createNotificationChannel(new NotificationChannel(
                    CHANNEL, context.getString(R.string.notifications), NotificationManager.IMPORTANCE_DEFAULT));
        }
        // What the home screen's icon does: brings LowMail back as it was.
        Intent open = new Intent(context, MainActivity.class)
                .setAction(Intent.ACTION_MAIN)
                .addCategory(Intent.CATEGORY_LAUNCHER)
                .addFlags(Intent.FLAG_ACTIVITY_NEW_TASK);
        Notification notification = new NotificationCompat.Builder(context, CHANNEL)
                .setSmallIcon(R.drawable.ic_notification)
                .setColor(context.getColor(R.color.brand))
                .setContentTitle(title)
                .setContentText(body)
                .setStyle(new NotificationCompat.BigTextStyle().bigText(body))
                .setContentIntent(PendingIntent.getActivity(context, 0, open, PendingIntent.FLAG_IMMUTABLE))
                .setAutoCancel(true)
                .build();
        manager.notify(tag, 0, notification);
    }

    /** Asks for the permission when Android has one and LowMail is on screen to ask. */
    private boolean notificationsAllowed() throws Exception {
        if (Build.VERSION.SDK_INT >= Build.VERSION_CODES.TIRAMISU
                && context.checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED) {
            MainActivity there = activity.get();
            if (there == null || !there.isOnScreen()) return false;
            synchronized (asking) {
                CompletableFuture<Boolean> answer = new CompletableFuture<>();
                boolean granted = ask(answer, shown -> {
                    permission = answer;
                    shown.askNotifications();
                });
                if (!granted) return false;
            }
        }
        return context.getSystemService(NotificationManager.class).areNotificationsEnabled();
    }

    private void paint(int color) {
        background = color;
        main.post(() -> {
            MainActivity shown = activity.get();
            if (shown != null) shown.paint(color);
        });
    }

    /** The page's colour, if it told one; for an activity made after it did. */
    Integer background() {
        return background;
    }

    private interface Question {
        void ask(MainActivity shown);
    }

    /** Asks on the main thread and waits for the answer on this one. */
    private <T> T ask(CompletableFuture<T> answer, Question question) throws Exception {
        if (Looper.myLooper() == Looper.getMainLooper()) {
            throw new IllegalStateException("The main thread cannot wait for an answer");
        }
        main.post(() -> {
            MainActivity shown = activity.get();
            if (shown == null || !shown.isOnScreen()) {
                answer.completeExceptionally(new IllegalStateException("LowMail is not on screen"));
                return;
            }
            try {
                question.ask(shown);
            } catch (RuntimeException e) {
                answer.completeExceptionally(e);
            }
        });
        try {
            return answer.get();
        } catch (ExecutionException e) {
            throw e.getCause() instanceof Exception ? (Exception) e.getCause() : e;
        }
    }

    /** The document the person made, or null when they cancelled. */
    void saveTargetChosen(Uri document) {
        if (target != null) {
            target.complete(document);
            target = null;
        } else if (document != null) {
            // Android ended LowMail while the person was choosing.
            Documents.delete(context, document);
        }
    }

    void notificationsAnswered(boolean granted) {
        if (permission != null) permission.complete(granted);
        permission = null;
    }

    /** Nobody will answer what is being asked: the same as cancelling. */
    public void abandon() {
        saveTargetChosen(null);
        notificationsAnswered(false);
    }
}
