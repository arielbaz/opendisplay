# OpenDisplay Sender for Windows

Émetteur Windows → Android compatible avec l'application [OpenDisplay](https://github.com/peetzweg/opendisplay) existante (protocole pv 3, voir `PROTOCOL.md` du dépôt amont). Dérivé d'OpenDisplay, sous licence GPL-3.0.

Votre téléphone Android devient un second écran de Windows, en USB (via adb) ou en Wi-Fi (Bonjour).

## Fonctions
- Branchement USB : détection automatique, démarrage de l'app Android, image en moins d'une seconde.
- Wi-Fi : découverte Bonjour, dernière adresse mémorisée ; le câble USB reste prioritaire.
- Écran virtuel à la taille exacte du téléphone ([Virtual Display Driver](https://github.com/VirtualDrivers/Virtual-Display-Driver)), suivi de la rotation.
- Image envoyée immédiatement, puis bascule en plein écran dès que l'écran virtuel est prêt.
- 60 images/s par défaut, H.264 faible latence (ffmpeg + libx264).
- Tactile et défilement du récepteur vers la souris Windows.

## Prérequis
- Windows 10/11 64 bits ; téléphone avec OpenDisplay Receiver et débogage USB activé.
- `install_virtual_display.ps1` installe l'écran virtuel (administrateur, une seule fois).
- `install_autostart.ps1` lance l'émetteur à l'ouverture de session.

## Compiler
```
cd go
# placer ffmpeg.exe, adb.exe, AdbWinApi.dll, AdbWinUsbApi.dll dans go/assets/
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -tags embedtools -ldflags "-s -w -H=windowsgui" -o OpenDisplaySender.exe .
```
Sans `-tags embedtools`, ffmpeg et adb doivent être dans le PATH. `go test ./...` lance les tests.

## Limites
- Pas d'accès USB sans débogage (mode accessoire AOA) dans la version Go ; il existe dans `opendisplay_sender.py`.
- Ne pas lancer en même temps un autre émetteur OpenDisplay pour Windows.
- Les binaires ffmpeg (GPL) et adb ne sont pas inclus dans ce dépôt.

## Licence
GPL-3.0, comme OpenDisplay.
