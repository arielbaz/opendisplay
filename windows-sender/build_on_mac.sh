#!/usr/bin/env bash
# Produit OpenDisplaySender.exe depuis un Mac, sans Windows ni VM :
# commit, création (ou mise à jour) du dépôt GitHub privé, lancement du workflow
# build-windows-exe sur une machine Windows GitHub, puis téléchargement de l'exe.
#
# Prérequis : git et gh (gh auth login déjà fait sur ce Mac).
# Usage : ./build_on_mac.sh [nom-du-depot]      (défaut : opendisplay-windows)
set -euo pipefail

REPO_NAME="${1:-opendisplay-windows}"
cd "$(dirname "$0")"

OWNER="$(gh api user --jq .login)"
FULL="$OWNER/$REPO_NAME"
echo "Dépôt : $FULL"

if [ ! -d .git ]; then
  git init -q -b main
fi
git add -A
if ! git diff --cached --quiet; then
  git -c user.name="$OWNER" -c user.email="$OWNER@users.noreply.github.com" \
    commit -q -m "OpenDisplay sender Windows"
fi

if gh repo view "$FULL" >/dev/null 2>&1; then
  git remote get-url origin >/dev/null 2>&1 || git remote add origin "https://github.com/$FULL.git"
  git push -q -u origin main
else
  gh repo create "$FULL" --private --source=. --remote=origin --push
fi

echo "Lancement du workflow build-windows-exe..."
gh workflow run build-windows-exe --repo "$FULL"
sleep 10
RUN_ID="$(gh run list --repo "$FULL" --workflow build-windows-exe --limit 1 \
  --json databaseId --jq '.[0].databaseId')"
gh run watch "$RUN_ID" --repo "$FULL" --exit-status

gh run download "$RUN_ID" --repo "$FULL" --name OpenDisplaySender-windows --dir dist-win
echo "OK : dist-win/OpenDisplaySender.exe (et install_autostart.ps1, install_virtual_display.ps1)"
