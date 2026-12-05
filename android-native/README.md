# Android Native v3

This is the Java native Android client for PRD v3.

Current scope:

- Chat-first customer home screen.
- Left drawer for profile, products, cart, orders, and local chat history.
- Debug-only backend address setting inside the profile page.
- Local chat/session persistence with SQLite.
- Login and authenticated SSE chat through the Go backend.

Build:

```bash
ANDROID_HOME=/opt/homebrew/share/android-commandlinetools gradle assembleDebug
```

For a project-local Apple Silicon Mac build and a USB-connected Android phone,
run these commands from the repository root (no Android Studio or emulator):

```bash
bash scripts/setup-android-mac.sh
bash scripts/android-device.sh build
bash scripts/dev.sh start
bash scripts/android-device.sh install
```

This build uses `http://127.0.0.1:8080/api/v1` through `adb reverse`.
The APK is `android-native/app/build/outputs/apk/debug/app-debug.apk`.
After reconnecting USB, run `bash scripts/android-device.sh connect`.
See [the Mac guide](../docs/MAC_SETUP.md) for device authorization and stop commands.
