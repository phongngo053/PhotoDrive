$ErrorActionPreference = 'Stop'
Add-Type -AssemblyName System.Windows.Forms
Add-Type -AssemblyName System.Drawing
[Windows.Forms.Application]::EnableVisualStyles()
$form = [Windows.Forms.Form]::new()
$form.Icon = [Drawing.Icon]::ExtractAssociatedIcon($env:PD_EXE)
$form.Text = 'Cập nhật PhotoDrive'
$form.StartPosition = 'CenterScreen'
$form.FormBorderStyle = 'FixedDialog'
$form.MaximizeBox = $false
$form.MinimizeBox = $false
$form.BackColor = [Drawing.Color]::White
$form.Font = [Drawing.Font]::new('Segoe UI',10)
$form.ClientSize = [Drawing.Size]::new(462,218)
$label = [Windows.Forms.Label]::new()
$label.SetBounds(24,22,414,112)
$label.Text = $env:PD_MESSAGE
$later = [Windows.Forms.Button]::new()
$later.SetBounds(190,152,110,40)
$later.Text = 'Để sau'
$later.DialogResult = 'Cancel'
$install = [Windows.Forms.Button]::new()
$install.SetBounds(312,152,126,40)
$install.Text = 'Cài đặt'
$install.ForeColor = [Drawing.Color]::White
$install.BackColor = [Drawing.Color]::FromArgb(8,102,92)
$install.FlatStyle = 'Flat'
$install.DialogResult = 'OK'
$form.Controls.AddRange(@($label,$later,$install))
$form.CancelButton = $later
if (!$env:PD_TAG) {
    $install.Visible = $false
    $later.Left = 328
    $later.Text = 'Đóng'
}
Set-PhotoDriveTaskbar $form.Handle
if ($form.ShowDialog() -eq 'OK') { [Console]::WriteLine('install') }
$form.Dispose()
