@echo off
REM Compile OpenDisplaySender.exe (Python 3.10+ requis).
REM ffmpeg.exe doit se trouver dans ce dossier : il est embarqué dans l'exe.
REM Résultat : dist\OpenDisplaySender.exe (fichier unique, prêt à installer).

if not exist ffmpeg.exe (
  echo ffmpeg.exe introuvable dans ce dossier. Telecharge ffmpeg pour Windows et copie ffmpeg.exe ici.
  exit /b 1
)

python -m pip install -r requirements.txt pyinstaller || exit /b 1
python -m PyInstaller --onefile --console --name OpenDisplaySender ^
  --add-binary "ffmpeg.exe;." ^
  --collect-binaries libusb_package ^
  --hidden-import usb.backend.libusb1 ^
  opendisplay_sender.py || exit /b 1

copy /Y install_autostart.ps1 dist\ >nul
copy /Y install_virtual_display.ps1 dist\ >nul

echo.
echo Termine : dist\OpenDisplaySender.exe
echo Test    : dist\OpenDisplaySender.exe --source test --transport tcp   (sans telephone)
echo Auto    : dans dist\, PowerShell : .\install_autostart.ps1
