package com.srvmon.panel;

import android.app.Activity;
import android.os.Build;
import android.os.Bundle;
import android.os.Handler;
import android.os.PowerManager;
import android.view.KeyEvent;
import android.view.View;
import android.view.WindowManager;

import org.json.JSONObject;

/** Pantalla completa que muestra lo que envía srvmon por USB. */
public class MainActivity extends Activity implements Link.Listener {
    private static final int SCREEN_OFF_DELAY = 15000;

    private final Handler handler = new Handler();
    private PanelView panel;
    private Link link;

    private final Runnable letSleep = new Runnable() {
        @Override public void run() {
            // Sin servidor: deja que el teléfono apague la pantalla y ahorre batería.
            getWindow().clearFlags(WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON);
        }
    };

    @Override protected void onCreate(Bundle state) {
        super.onCreate(state);
        getWindow().addFlags(WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON
                | WindowManager.LayoutParams.FLAG_TURN_SCREEN_ON
                | WindowManager.LayoutParams.FLAG_SHOW_WHEN_LOCKED
                | WindowManager.LayoutParams.FLAG_DISMISS_KEYGUARD);
        panel = new PanelView(this);
        setContentView(panel);
        panel.setOnSystemUiVisibilityChangeListener(new View.OnSystemUiVisibilityChangeListener() {
            @Override public void onSystemUiVisibilityChange(int v) { hideBars(); }
        });
        link = new Link(this);
        link.start();
        handler.postDelayed(letSleep, SCREEN_OFF_DELAY);
    }

    @Override public void onWindowFocusChanged(boolean focus) {
        super.onWindowFocusChanged(focus);
        if (focus) hideBars();
    }

    private void hideBars() {
        panel.setSystemUiVisibility(View.SYSTEM_UI_FLAG_LAYOUT_STABLE | View.SYSTEM_UI_FLAG_LAYOUT_FULLSCREEN
                | View.SYSTEM_UI_FLAG_LAYOUT_HIDE_NAVIGATION | View.SYSTEM_UI_FLAG_FULLSCREEN
                | View.SYSTEM_UI_FLAG_HIDE_NAVIGATION | View.SYSTEM_UI_FLAG_IMMERSIVE_STICKY);
    }

    @Override public void onConnected() {
        handler.post(new Runnable() {
            @Override public void run() {
                handler.removeCallbacks(letSleep);
                getWindow().addFlags(WindowManager.LayoutParams.FLAG_KEEP_SCREEN_ON);
                wake();
            }
        });
    }

    @SuppressWarnings("deprecation")
    private void wake() {
        PowerManager pm = (PowerManager) getSystemService(POWER_SERVICE);
        pm.newWakeLock(PowerManager.SCREEN_BRIGHT_WAKE_LOCK | PowerManager.ACQUIRE_CAUSES_WAKEUP, "srvmon:wake").acquire(3000);
    }

    @Override public void onFrame(final JSONObject frame) {
        handler.post(new Runnable() {
            @Override public void run() { panel.setFrame(frame); }
        });
    }

    @Override public void onDisconnected() {
        handler.post(new Runnable() {
            @Override public void run() {
                panel.setOffline();
                handler.removeCallbacks(letSleep);
                handler.postDelayed(letSleep, SCREEN_OFF_DELAY);
            }
        });
    }

    @Override public boolean onKeyDown(int code, KeyEvent e) {
        if (code == KeyEvent.KEYCODE_VOLUME_UP || code == KeyEvent.KEYCODE_VOLUME_DOWN) {
            panel.turnPage(code == KeyEvent.KEYCODE_VOLUME_UP ? 1 : -1);
            return true;
        }
        return super.onKeyDown(code, e);
    }

    @Override protected void onDestroy() {
        handler.removeCallbacksAndMessages(null);
        // Salir con «Atrás» es voluntario: el servidor no debe reabrir la app.
        link.close(isFinishing());
        super.onDestroy();
    }
}
