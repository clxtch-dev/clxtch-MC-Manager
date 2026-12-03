# Copyright (c) 2026 clxtch.dev
#Requires -Version 5.1
#Requires -RunAsAdministrator
#Requires -Modules Hyper-V
[CmdletBinding()]
param(
    [ValidatePattern('^[a-zA-Z0-9_-]{1,50}$')][string]$Name = 'clxtch-worker',
    [Parameter(Mandatory)][string]$SwitchName,
    [Parameter(Mandatory)][string]$SystemVhdx,
    [Parameter(Mandatory)][string]$DataVhdx,
    [ValidateRange(2,64)][int]$Processors = 4,
    [ValidateRange(4,256)][int]$MemoryGiB = 8
)
$ErrorActionPreference = 'Stop'
if (Get-VM -Name $Name -ErrorAction SilentlyContinue) { throw "VM $Name already exists." }
Get-VMSwitch -Name $SwitchName | Out-Null
$system = (Resolve-Path -LiteralPath $SystemVhdx).ProviderPath
$data = (Resolve-Path -LiteralPath $DataVhdx).ProviderPath
if ($system -eq $data) { throw 'System and data virtual disks must be different.' }
foreach ($path in @($system,$data)) {
    if ([IO.Path]::GetExtension($path) -ne '.vhdx') { throw 'Both disks must be existing VHDX files.' }
    $disk = Get-VHD -Path $path
    if ($disk.Attached) { throw "Virtual disk is already attached: $path" }
}
$vm = New-VM -Name $Name -Generation 2 -MemoryStartupBytes ($MemoryGiB * 1GB) -VHDPath $system -SwitchName $SwitchName
Set-VMProcessor -VM $vm -Count $Processors
Set-VMFirmware -VM $vm -EnableSecureBoot On -SecureBootTemplate MicrosoftUEFICertificateAuthority
Add-VMHardDiskDrive -VM $vm -Path $data
Set-VM -VM $vm -AutomaticStartAction Start -AutomaticStopAction ShutDown
Get-VM -Name $Name | Select-Object Name, State, ProcessorCount, MemoryStartup
