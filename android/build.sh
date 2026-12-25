#!/bin/sh
# Recompila panel.apk. Solo hace falta si cambias la app: el APK ya va incluido.
# Requiere JDK 17+, build-tools y la plataforma android-19 del SDK de Android.
set -eu
cd "$(dirname "$0")"
SDK=${ANDROID_SDK_ROOT:-$HOME/Android/Sdk}
BT=${BUILD_TOOLS:-$(ls -d "$SDK"/build-tools/* | sort -V | tail -1)}
JAR=$SDK/platforms/android-19/android.jar
VERSION=$(cat VERSION)
OUT=$(mktemp -d)
trap 'rm -rf "$OUT"' EXIT
KEY=${PANEL_KEYSTORE:-$PWD/panel.keystore} # no se publica; si se pierde, srvmon reinstala la app

"$BT/aapt2" compile --dir res -o "$OUT/res.zip"
"$BT/aapt2" link -I "$JAR" --manifest AndroidManifest.xml --version-code "$VERSION" --version-name "$VERSION" \
  -o "$OUT/app.apk" "$OUT/res.zip"
mkdir "$OUT/cls"
javac -nowarn -Xlint:-options -source 8 -target 8 -bootclasspath "$JAR" -d "$OUT/cls" src/com/srvmon/panel/*.java
"$BT/d8" --release --min-api 19 --lib "$JAR" --output "$OUT" $(find "$OUT/cls" -name '*.class')
(cd "$OUT" && jar uf0M app.apk classes.dex)
"$BT/zipalign" -f 4 "$OUT/app.apk" "$OUT/aligned.apk"
[ -f "$KEY" ] || keytool -genkeypair -keystore "$KEY" -storepass srvmon-panel -alias panel -keyalg RSA -keysize 2048 \
  -validity 10000 -dname CN=srvmon
"$BT/apksigner" sign --ks "$KEY" --ks-pass pass:srvmon-panel --min-sdk-version 19 --out ../panel.apk "$OUT/aligned.apk"
rm -f ../panel.apk.idsig
"$BT/apksigner" verify --min-sdk-version 19 ../panel.apk
echo "panel.apk versión $VERSION"
