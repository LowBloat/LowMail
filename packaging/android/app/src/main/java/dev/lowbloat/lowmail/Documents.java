package dev.lowbloat.lowmail;

import android.content.ContentResolver;
import android.content.Context;
import android.database.Cursor;
import android.net.Uri;
import android.provider.DocumentsContract;
import android.provider.OpenableColumns;
import android.util.Log;

import java.io.File;
import java.io.FileInputStream;
import java.io.FileNotFoundException;
import java.io.FileOutputStream;
import java.io.IOException;
import java.io.InputStream;
import java.io.OutputStream;

/**
 * Copies between documents the person chose in Android's file picker, which
 * have an address but no path, and files of the app, which is what Go reads
 * and writes.
 */
public final class Documents {
    private static final String TAG = "LowMail";

    private Documents() {
    }

    /**
     * Copies a chosen document to a folder of its own in the cache, under the
     * name it has. Go empties cache/wails-picker when it starts.
     */
    public static File copyIn(Context context, Uri document) throws IOException {
        File folder = new File(context.getCacheDir(), "wails-picker/" + System.nanoTime());
        if (!folder.mkdirs()) throw new IOException("Could not create " + folder);
        File file = new File(folder, name(context.getContentResolver(), document));
        try (InputStream in = context.getContentResolver().openInputStream(document);
             OutputStream out = new FileOutputStream(file)) {
            if (in == null) throw new FileNotFoundException(document.toString());
            copy(in, out);
        }
        return file;
    }

    /** Writes a file of the app to the document the person made for it. */
    static void copyOut(Context context, File file, Uri document) throws IOException {
        try (InputStream in = new FileInputStream(file);
             OutputStream out = openToWrite(context.getContentResolver(), document)) {
            if (out == null) throw new FileNotFoundException(document.toString());
            copy(in, out);
        } catch (IOException | RuntimeException e) {
            delete(context, document);
            throw e;
        }
    }

    /** Removes a document that was made but not written, if its provider lets us. */
    static void delete(Context context, Uri document) {
        try {
            DocumentsContract.deleteDocument(context.getContentResolver(), document);
        } catch (IOException | RuntimeException e) {
            Log.w(TAG, "An unfinished document could not be removed", e);
        }
    }

    /** "wt" also empties a file being replaced; not every provider knows it. */
    private static OutputStream openToWrite(ContentResolver resolver, Uri document) throws IOException {
        try {
            return resolver.openOutputStream(document, "wt");
        } catch (FileNotFoundException | IllegalArgumentException | UnsupportedOperationException e) {
            return resolver.openOutputStream(document, "w");
        }
    }

    private static String name(ContentResolver resolver, Uri document) {
        String[] columns = {OpenableColumns.DISPLAY_NAME};
        String name = null;
        try (Cursor row = resolver.query(document, columns, null, null, null)) {
            if (row != null && row.moveToFirst()) name = row.getString(0);
        } catch (RuntimeException e) {
            Log.w(TAG, "A chosen file did not tell its name", e);
        }
        // The provider is another app: its name must not lead out of the folder.
        name = name == null ? "" : new File(name).getName();
        return name.isEmpty() || name.equals(".") || name.equals("..") ? "document" : name;
    }

    private static void copy(InputStream in, OutputStream out) throws IOException {
        byte[] buffer = new byte[64 * 1024];
        for (int n; (n = in.read(buffer)) > 0; ) {
            out.write(buffer, 0, n);
        }
    }
}
