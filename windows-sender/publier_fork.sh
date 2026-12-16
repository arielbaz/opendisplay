#!/usr/bin/env bash
# Crée le fork public de peetzweg/opendisplay et y ajoute l'émetteur Windows (dossier windows-sender/).
# Prérequis : gh auth login (une fois). Usage : ./publier_fork.sh
set -euo pipefail
SRC="$(cd "$(dirname "$0")" && pwd)"
gh repo fork peetzweg/opendisplay --clone=false
USER_GH="$(gh api user --jq .login)"
TMP="$(mktemp -d)"
git clone "https://github.com/$USER_GH/opendisplay.git" "$TMP/opendisplay"
cd "$TMP/opendisplay"
git checkout -b windows-sender
mkdir windows-sender
rsync -a --exclude .git --exclude go/assets --exclude __pycache__ "$SRC/" windows-sender/
git add windows-sender
git commit -m "Add Windows sender (USB/Wi-Fi, virtual display, 60 fps, touch input)"
git push -u origin windows-sender
gh repo edit "$USER_GH/opendisplay" --default-branch windows-sender --description "OpenDisplay fork with a Windows to Android sender"
echo "Publié : https://github.com/$USER_GH/opendisplay"
