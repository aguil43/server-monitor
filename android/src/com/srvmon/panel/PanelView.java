package com.srvmon.panel;

import android.content.Context;
import android.graphics.Canvas;
import android.graphics.LinearGradient;
import android.graphics.Paint;
import android.graphics.Path;
import android.graphics.RectF;
import android.graphics.Shader;
import android.graphics.Typeface;
import android.text.TextUtils;
import android.text.TextPaint;
import android.view.MotionEvent;
import android.view.View;

import org.json.JSONArray;
import org.json.JSONObject;

/** Dibuja el panel con Canvas: no depende del WebView, muy antiguo en Android 4.4. */
class PanelView extends View {
    private static final int BG = 0xFF06070A, CARD = 0xFF14161C, EDGE = 0xFF2A2D36, TRACK = 0xFF2A2D36;
    private static final int INK = 0xFFF2F4F8, INK2 = 0xFF9AA0AE;
    private static final int CPU = 0xFF2DD4BF, MEM = 0xFFA78BFA, DISK = 0xFF8FA3BF, DOWN = 0xFFF59E0B, UP = 0xFF60A5FA;
    private static final int GOOD = 0xFF4ADE80, WARN = 0xFFFBBF24, BAD = 0xFFF87171;
    private static final int PAGES = 3;

    private final TextPaint text = new TextPaint(Paint.ANTI_ALIAS_FLAG);
    private final Paint fill = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final Paint line = new Paint(Paint.ANTI_ALIAS_FLAG);
    private final RectF r = new RectF();
    private final Path path = new Path();
    private final Typeface bold = Typeface.create("sans-serif", Typeface.BOLD);
    private final Typeface light = Typeface.create("sans-serif-light", Typeface.NORMAL);

    private JSONObject f;
    private boolean online;
    private int page, frames;
    private float u; // unidad: 1/100 del lado corto
    private float downX, downY;

    PanelView(Context c) {
        super(c);
        setBackgroundColor(BG);
        line.setStyle(Paint.Style.STROKE);
        line.setStrokeJoin(Paint.Join.ROUND);
    }

    void setFrame(JSONObject frame) {
        f = frame;
        online = true;
        frames++;
        invalidate();
    }

    void setOffline() {
        online = false;
        invalidate();
    }

    void turnPage(int d) {
        page = (page + d + PAGES) % PAGES;
        invalidate();
    }

    @Override public boolean onTouchEvent(MotionEvent e) {
        if (e.getAction() == MotionEvent.ACTION_DOWN) {
            downX = e.getX();
            downY = e.getY();
        } else if (e.getAction() == MotionEvent.ACTION_UP) {
            float dx = e.getX() - downX, dy = e.getY() - downY;
            if (Math.abs(dx) > 8 * u && Math.abs(dx) > Math.abs(dy)) turnPage(dx < 0 ? 1 : -1);
            else if (Math.abs(dx) < 4 * u && Math.abs(dy) < 4 * u) turnPage(1);
        }
        return true;
    }

    @Override protected void onDraw(Canvas c) {
        float w = getWidth(), h = getHeight();
        u = Math.min(w, h) / 100f;
        if (f == null) {
            message(c, w, h, "srvmon", "Esperando al servidor por USB…");
            return;
        }
        // Desplaza la imagen unos píxeles cada minuto para no marcar pantallas AMOLED.
        int step = frames / 30;
        c.translate((step % 5 - 2) * u * .3f, (step / 5 % 5 - 2) * u * .3f);

        float m = 2.5f * u, y = header(c, m, w - m);
        String alert = f.optString("alert");
        if (alert.length() > 0) y = alert(c, m, y, w - m, alert);
        float bottom = h - 5.5f * u;
        boolean wide = w > h;
        if (page == 0) system(c, m, y, w - m, bottom, wide);
        else if (page == 1) resources(c, m, y, w - m, bottom, wide);
        else security(c, m, y, w - m, bottom, wide);
        for (int i = 0; i < PAGES; i++) {
            fill.setColor(i == page ? INK : 0xFF4B505C);
            float x = w / 2 + (i - 1) * 4.5f * u, half = i == page ? 1.5f * u : .7f * u;
            r.set(x - half, h - 3.4f * u, x + half, h - 2f * u);
            c.drawRoundRect(r, u, u, fill);
        }
    }

    private void message(Canvas c, float w, float h, String title, String sub) {
        put(c, title, w / 2, h / 2 - 2 * u, 9, INK, bold, Paint.Align.CENTER, w);
        put(c, sub, w / 2, h / 2 + 6 * u, 4.2f, INK2, Typeface.DEFAULT, Paint.Align.CENTER, w - 6 * u);
    }

    private float header(Canvas c, float x0, float x1) {
        float base = 7f * u;
        fill.setColor(online ? GOOD : BAD);
        c.drawCircle(x0 + 1.6f * u, base - 1.6f * u, 1.1f * u, fill);
        float clock = put(c, f.optString("clock"), x1, base, 6, INK, light, Paint.Align.RIGHT, 40 * u);
        float x = x0 + 4.5f * u, room = x1 - clock - 3 * u - x;
        float name = put(c, f.optString("host"), x, base, 5, INK, bold, Paint.Align.LEFT, room);
        String sub = online ? "activo " + f.optString("uptime") : "sin conexión";
        put(c, sub, x + name + 2 * u, base, 3.4f, online ? INK2 : BAD, Typeface.DEFAULT, Paint.Align.LEFT, room - name - 2 * u);
        return base + 3.5f * u;
    }

    private float alert(Canvas c, float x0, float y, float x1, String msg) {
        int color = "critical".equals(f.optString("alert_level")) ? BAD : WARN;
        r.set(x0, y, x1, y + 8 * u);
        fill.setColor((color & 0xFFFFFF) | 0x33000000);
        c.drawRoundRect(r, 2 * u, 2 * u, fill);
        put(c, msg, x0 + 2.5f * u, y + 5.4f * u, 3.8f, color, bold, Paint.Align.LEFT, x1 - x0 - 5 * u);
        return y + 10 * u;
    }

    /* ---- Páginas ---- */

    private void system(Canvas c, float x0, float y0, float x1, float y1, boolean wide) {
        float g = 2 * u, w = x1 - x0, h = y1 - y0;
        if (wide) {
            float cw = (w - g) / 2, ch = (h - g) / 2;
            cpu(c, x0, y0, cw, ch);
            memory(c, x0 + cw + g, y0, cw, ch);
            network(c, x0, y0 + ch + g, cw, ch);
            disks(c, x0 + cw + g, y0 + ch + g, cw, ch);
        } else {
            float ch = (h - 3 * g) / 4;
            cpu(c, x0, y0, w, ch);
            memory(c, x0, y0 + ch + g, w, ch);
            network(c, x0, y0 + 2 * (ch + g), w, ch);
            disks(c, x0, y0 + 3 * (ch + g), w, ch);
        }
    }

    private void cpu(Canvas c, float x, float y, float w, float h) {
        card(c, x, y, w, h, "PROCESADOR", CPU, f.optString("load"));
        graph(c, x, y, w, h, "cpu_hist", 100, CPU);
        big(c, x, y, f.optString("cpu"), "%");
    }

    private void memory(Canvas c, float x, float y, float w, float h) {
        card(c, x, y, w, h, "MEMORIA", MEM, f.optString("mem_text"));
        graph(c, x, y, w, h, "mem_hist", 100, MEM);
        big(c, x, y, f.optString("mem"), "%");
    }

    private void network(Canvas c, float x, float y, float w, float h) {
        card(c, x, y, w, h, "RED", DOWN, "");
        double max = Math.max(peak("rx_hist"), peak("tx_hist"));
        graph(c, x, y, w, h, "rx_hist", max, DOWN);
        graph(c, x, y, w, h, "tx_hist", max, UP);
        float bx = x + 3 * u, by = y + 11.5f * u;
        float a = put(c, "↓ " + f.optString("rx"), bx, by, 5, DOWN, bold, Paint.Align.LEFT, w / 2 - 4 * u);
        put(c, "↑ " + f.optString("tx"), bx + a + 4 * u, by, 5, UP, bold, Paint.Align.LEFT, w - a - 10 * u);
    }

    private void disks(Canvas c, float x, float y, float w, float h) {
        card(c, x, y, w, h, "DISCOS", DISK, f.optString("io"));
        JSONArray a = f.optJSONArray("disks");
        float top = y + 8 * u, room = h - 9.5f * u;
        int n = a == null ? 0 : Math.min(a.length(), (int) (room / (6.8f * u)));
        float step = n == 0 ? 0 : Math.min(room / n, 11 * u);
        for (int i = 0; i < n; i++) {
            JSONObject d = a.optJSONObject(i);
            bar(c, x + 3 * u, top + i * step, w - 6 * u, d.optString("name"), d.optString("text"), d.optDouble("pct"), DISK);
        }
    }

    private void resources(Canvas c, float x0, float y0, float x1, float y1, boolean wide) {
        float g = 2 * u, w = x1 - x0, h = y1 - y0;
        if (wide) {
            rows(c, x0, y0, (w - g) * .62f, h, "PROCESOS", CPU, "procs", "Sin datos");
            rows(c, x0 + (w - g) * .62f + g, y0, (w - g) * .38f, h, "SERVICIOS", GOOD, "services", "Ninguno vigilado");
        } else {
            rows(c, x0, y0, w, (h - g) * .68f, "PROCESOS", CPU, "procs", "Sin datos");
            rows(c, x0, y0 + (h - g) * .68f + g, w, (h - g) * .32f, "SERVICIOS", GOOD, "services", "Ninguno vigilado");
        }
    }

    private void security(Canvas c, float x0, float y0, float x1, float y1, boolean wide) {
        float g = 2 * u, w = x1 - x0, h = y1 - y0, cw = (w - 2 * g) / 3, ch = 17 * u;
        stat(c, x0, y0, cw, ch, "ACCESOS 24 H", f.optString("logins"), GOOD);
        stat(c, x0 + cw + g, y0, cw, ch, "FALLOS 24 H", f.optString("failures"), BAD);
        stat(c, x0 + 2 * (cw + g), y0, cw, ch, "SESIONES", f.optString("sessions"), UP);
        rows(c, x0, y0 + ch + g, w, h - ch - g, "ACCESOS RECIENTES", DOWN, "access", "Sin accesos registrados");
    }

    /* ---- Piezas ---- */

    private void card(Canvas c, float x, float y, float w, float h, String title, int color, String extra) {
        r.set(x, y, x + w, y + h);
        fill.setColor(CARD);
        c.drawRoundRect(r, 3 * u, 3 * u, fill);
        line.setColor(EDGE);
        line.setStrokeWidth(Math.max(1, .25f * u));
        c.drawRoundRect(r, 3 * u, 3 * u, line);
        float t = put(c, title, x + 3 * u, y + 5.4f * u, 3.3f, color, bold, Paint.Align.LEFT, w - 6 * u);
        put(c, extra, x + w - 3 * u, y + 5.4f * u, 3.3f, INK2, Typeface.DEFAULT, Paint.Align.RIGHT, w - t - 9 * u);
    }

    private void big(Canvas c, float x, float y, String v, String unit) {
        float a = put(c, v, x + 3 * u, y + 14 * u, 9, INK, bold, Paint.Align.LEFT, 40 * u);
        put(c, unit, x + 3 * u + a + u, y + 14 * u, 4.5f, INK2, Typeface.DEFAULT, Paint.Align.LEFT, 10 * u);
    }

    private void stat(Canvas c, float x, float y, float w, float h, String title, String v, int color) {
        card(c, x, y, w, h, title, color, "");
        put(c, v, x + 3 * u, y + h - 3 * u, 8, INK, bold, Paint.Align.LEFT, w - 6 * u);
    }

    private double peak(String key) {
        JSONArray a = f.optJSONArray(key);
        double m = 1024;
        for (int i = 0; a != null && i < a.length(); i++) m = Math.max(m, a.optDouble(i, 0));
        return m;
    }

    private void graph(Canvas c, float x, float y, float w, float h, String key, double max, int color) {
        JSONArray a = f.optJSONArray(key);
        float top = y + 16 * u, bottom = y + h - 1.5f * u;
        if (a == null || a.length() < 2 || bottom - top < 4 * u) return;
        int slots = Math.max(f.optInt("slots", 60), a.length());
        float x1 = x + w - u, dx = (w - 2 * u) / (slots - 1);
        path.rewind();
        float first = x1 - (a.length() - 1) * dx;
        for (int i = 0; i < a.length(); i++) {
            float px = first + i * dx, py = bottom - (float) (Math.min(a.optDouble(i, 0), max) / max) * (bottom - top);
            if (i == 0) path.moveTo(px, py); else path.lineTo(px, py);
        }
        line.setColor(color);
        line.setStrokeWidth(.6f * u);
        c.drawPath(path, line);
        path.lineTo(x1, bottom);
        path.lineTo(first, bottom);
        path.close();
        int rgb = color & 0xFFFFFF;
        fill.setShader(new LinearGradient(0, top, 0, bottom, 0x66000000 | rgb, rgb, Shader.TileMode.CLAMP));
        c.drawPath(path, fill);
        fill.setShader(null);
    }

    private void bar(Canvas c, float x, float y, float w, String name, String value, double pct, int color) {
        float v = put(c, value, x + w, y + 3.4f * u, 3.3f, INK, bold, Paint.Align.RIGHT, w * .7f);
        put(c, name, x, y + 3.4f * u, 3.3f, INK2, Typeface.DEFAULT, Paint.Align.LEFT, w - v - 2 * u);
        r.set(x, y + 4.6f * u, x + w, y + 5.8f * u);
        fill.setColor(TRACK);
        c.drawRoundRect(r, .6f * u, .6f * u, fill);
        fill.setColor(pct >= 90 ? BAD : pct >= 75 ? WARN : color);
        r.right = x + w * (float) Math.max(.01, Math.min(1, pct / 100));
        c.drawRoundRect(r, .6f * u, .6f * u, fill);
    }

    /** Lista de filas {l: texto, r: valor, c: color opcional}. */
    private void rows(Canvas c, float x, float y, float w, float h, String title, int color, String key, String empty) {
        card(c, x, y, w, h, title, color, "");
        JSONArray a = f.optJSONArray(key);
        if (a == null || a.length() == 0) {
            put(c, empty, x + 3 * u, y + 12 * u, 3.8f, INK2, Typeface.DEFAULT, Paint.Align.LEFT, w - 6 * u);
            return;
        }
        float step = 6 * u, py = y + 11.5f * u;
        for (int i = 0; i < a.length() && py < y + h - 1.5f * u; i++, py += step) {
            JSONObject o = a.optJSONObject(i);
            float left = x + 3 * u;
            String k = o.optString("c");
            if (k.length() > 0) {
                fill.setColor("bad".equals(k) ? BAD : "warn".equals(k) ? WARN : "good".equals(k) ? GOOD : INK2);
                c.drawCircle(left + .9f * u, py - 1.3f * u, .9f * u, fill);
                left += 3.6f * u;
            }
            float v = put(c, o.optString("r"), x + w - 3 * u, py, 3.7f, INK2, Typeface.DEFAULT, Paint.Align.RIGHT, w * .5f);
            put(c, o.optString("l"), left, py, 3.9f, INK, Typeface.DEFAULT, Paint.Align.LEFT, x + w - 5 * u - v - left);
        }
    }

    /** Escribe un texto recortado al ancho disponible y devuelve lo que ocupa. */
    private float put(Canvas c, String s, float x, float y, float size, int color, Typeface face, Paint.Align align, float max) {
        if (s.length() == 0 || max <= 0) return 0;
        text.setTypeface(face);
        text.setTextSize(size * u);
        text.setColor(color);
        text.setTextAlign(Paint.Align.LEFT);
        String t = TextUtils.ellipsize(s, text, max, TextUtils.TruncateAt.END).toString();
        float w = text.measureText(t);
        text.setTextAlign(align);
        c.drawText(t, x, y, text);
        return w;
    }
}
