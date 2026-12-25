package com.srvmon.panel;

import android.net.LocalServerSocket;
import android.net.LocalSocket;
import android.os.Process;

import org.json.JSONException;
import org.json.JSONObject;

import java.io.BufferedReader;
import java.io.IOException;
import java.io.InputStreamReader;
import java.io.OutputStream;

/**
 * Recibe una línea JSON por actualización. En Android 4.4 no existe «adb reverse»,
 * así que es la app quien escucha y srvmon quien conecta con «adb forward».
 */
class Link extends Thread {
    interface Listener {
        void onConnected();
        void onFrame(JSONObject frame);
        void onDisconnected();
    }

    static final String SOCKET = "srvmon-panel";
    private static final int ROOT = 0, SHELL = 2000;

    private final Listener listener;
    private LocalServerSocket server;
    private LocalSocket client;
    private volatile boolean closed;

    Link(Listener l) {
        super("srvmon-link");
        listener = l;
    }

    @Override public void run() {
        while (!closed) {
            try {
                LocalServerSocket s = new LocalServerSocket(SOCKET);
                synchronized (this) { server = s; }
                while (!closed) serve(s.accept());
            } catch (IOException e) {
                // La instancia anterior puede tardar en soltar el socket.
                closeServer();
                try { sleep(500); } catch (InterruptedException ignored) { return; }
            }
        }
    }

    private void serve(LocalSocket s) {
        boolean connected = false;
        try {
            int uid = s.getPeerCredentials().getUid();
            if (uid != SHELL && uid != ROOT && uid != Process.myUid()) return; // solo adb, no otras apps
            synchronized (this) {
                client = s;
                if (closed) return;
            }
            OutputStream out = s.getOutputStream();
            out.write("srvmon 1\n".getBytes("UTF-8"));
            out.flush();
            BufferedReader in = new BufferedReader(new InputStreamReader(s.getInputStream(), "UTF-8"), 16384);
            s.setSoTimeout(30000);
            String line;
            while (!closed && (line = in.readLine()) != null) {
                try {
                    JSONObject frame = new JSONObject(line);
                    if (!connected) {
                        connected = true;
                        listener.onConnected();
                    }
                    listener.onFrame(frame);
                } catch (JSONException ignored) {
                    // trama dañada: llegará otra enseguida
                }
                out.write("ok\n".getBytes("UTF-8"));
                out.flush();
            }
        } catch (IOException ignored) {
            // cable desconectado
        } finally {
            synchronized (this) { client = null; }
            try { s.close(); } catch (IOException ignored) { }
            if (connected && !closed) listener.onDisconnected();
        }
    }

    private synchronized void closeServer() {
        if (server != null) {
            try { server.close(); } catch (IOException ignored) { }
            server = null;
        }
    }

    void close(final boolean byUser) {
        closed = true;
        interrupt();
        final LocalSocket c;
        synchronized (this) { c = client; }
        new Thread() { // la red no se toca desde el hilo de la interfaz
            @Override public void run() {
                if (c != null) {
                    try {
                        if (byUser) {
                            c.getOutputStream().write("bye\n".getBytes("UTF-8"));
                            c.getOutputStream().flush();
                        }
                        c.shutdownInput();
                        c.shutdownOutput();
                        c.close();
                    } catch (IOException ignored) { }
                }
                // accept() no se interrumpe al cerrar el socket: hay que despertarlo.
                try {
                    LocalSocket poke = new LocalSocket();
                    poke.connect(new android.net.LocalSocketAddress(SOCKET));
                    poke.close();
                } catch (IOException ignored) { }
                closeServer();
            }
        }.start();
    }
}
