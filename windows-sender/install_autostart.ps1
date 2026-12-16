# Lance OpenDisplaySender.exe automatiquement à l'ouverture de session Windows.
#
#   .\install_autostart.ps1            installe la tâche
#   .\install_autostart.ps1 -Uninstall supprime la tâche
#
# À lancer dans le dossier qui contient OpenDisplaySender.exe.
param([switch]$Uninstall)

$TaskName = "OpenDisplaySender"

if ($Uninstall) {
    schtasks /Delete /TN $TaskName /F | Out-Null
    if ($LASTEXITCODE -eq 0) { Write-Host "Tâche $TaskName supprimée." }
    else { Write-Host "Aucune tâche $TaskName à supprimer." }
    exit 0
}

$exe = Join-Path $PSScriptRoot "OpenDisplaySender.exe"
if (-not (Test-Path $exe)) {
    Write-Error "OpenDisplaySender.exe introuvable dans $PSScriptRoot"
    exit 1
}

schtasks /Create /TN $TaskName /TR "`"$exe`" --transport auto" /SC ONLOGON /RL HIGHEST /F | Out-Null
if ($LASTEXITCODE -ne 0) {
    Write-Error "Création de la tâche impossible : relance PowerShell en administrateur."
    exit 1
}
Write-Host "Tâche $TaskName installée. Le sender démarre à chaque ouverture de session."
