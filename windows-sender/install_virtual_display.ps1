# Installe le pilote d'écran virtuel (Virtual Display Driver, MIT) nécessaire à l'écran étendu.
#   - version officielle 25.5.2 de github.com/VirtualDrivers/Virtual-Display-Driver
#   - SHA-256 épinglé : le script refuse un installeur modifié
#   - Windows demande "Voulez-vous installer ce logiciel de périphérique ?" : choisir Installer
# À lancer une fois, en administrateur : clic droit > Exécuter avec PowerShell (ou PowerShell admin).
$ErrorActionPreference = 'Stop'

$principal = New-Object Security.Principal.WindowsPrincipal([Security.Principal.WindowsIdentity]::GetCurrent())
if (-not $principal.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) {
    Write-Error "Relance ce script en administrateur."
    exit 1
}

$url = 'https://github.com/VirtualDrivers/Virtual-Display-Driver/releases/download/25.5.2/Virtual.Display.Driver-v25.05.03-setup-x64.exe'
$sha = 'CA10B85BABECFB636C85B3F04D2306968D4F940DD3DD35767F866207BFBA846E'
$f = Join-Path $env:TEMP 'vdd-setup.exe'

Write-Host 'Téléchargement du pilote d''écran virtuel...'
Invoke-WebRequest -Uri $url -OutFile $f -UseBasicParsing
if ((Get-FileHash $f -Algorithm SHA256).Hash -ne $sha) {
    Remove-Item $f -Force
    throw 'Empreinte SHA-256 différente : installation annulée.'
}

Write-Host 'Installation. Clique sur Installer quand Windows le demande.'
Start-Process -FilePath $f -ArgumentList '/SILENT', '/SUPPRESSMSGBOXES', '/NORESTART', '/SP-' -Wait
Remove-Item $f -Force -ErrorAction SilentlyContinue

if (Test-Path 'C:\VirtualDisplayDriver\vdd_settings.xml') {
    Write-Host 'Pilote installé. Tu peux lancer le sender.'
} else {
    Write-Warning 'vdd_settings.xml introuvable : l''installation semble incomplète.'
}
