$ErrorActionPreference = 'Stop'
[Console]::InputEncoding = [Console]::OutputEncoding = [Text.UTF8Encoding]::new($false)
$initial = [Console]::ReadLine() | ConvertFrom-Json
Add-Type -AssemblyName System.Windows.Forms
Add-Type -AssemblyName System.Drawing
[Windows.Forms.Application]::EnableVisualStyles()
$form = [Windows.Forms.Form]::new()
$form.Text = 'PhotoDrive'
if ($initial.Icon) {
    $stream = [IO.MemoryStream]::new([Convert]::FromBase64String($initial.Icon))
    $form.Icon = [Drawing.Icon]::new($stream,32,32)
}
$form.StartPosition = 'CenterScreen'
$form.FormBorderStyle = 'FixedDialog'
$form.MaximizeBox = $false
$form.Font = [Drawing.Font]::new('Segoe UI',10)
$form.BackColor = [Drawing.Color]::White
$form.ClientSize = [Drawing.Size]::new(462,462)
function Add-FieldControl($kind,$caption,$y,$height=26,$x=30,$width=402) {
    $item = New-Object "System.Windows.Forms.$kind"
    $item.SetBounds($x,$y,$width,$height)
    $item.Text = $caption
    $form.Controls.Add($item)
    return $item
}
$title = Add-FieldControl Label 'Kết nối TeleCloud' 18 40
$title.Font = [Drawing.Font]::new('Segoe UI',16,[Drawing.FontStyle]::Bold)
$null = Add-FieldControl Label 'Link cloud (https://cloud.example.com)' 70
$server = Add-FieldControl TextBox $initial.URL 96
$null = Add-FieldControl Label 'Tên tài khoản' 137
$user = Add-FieldControl TextBox $initial.Username 163
$null = Add-FieldControl Label 'Mật khẩu' 204
$password = Add-FieldControl TextBox '' 230
$password.UseSystemPasswordChar = $true
$hint = Add-FieldControl Label 'Để trống nếu đã lưu mật khẩu cho tài khoản này.' 262 28
$hint.ForeColor = [Drawing.Color]::DimGray
$remember = Add-FieldControl CheckBox 'Lưu thông tin đăng nhập trên máy này' 295 32
$remember.Checked = $initial.Remember
$errorLabel = Add-FieldControl Label $initial.Message 335 54
$errorLabel.ForeColor = [Drawing.Color]::Firebrick
$cancel = Add-FieldControl Button 'Hủy' 399 38 182 100
$cancel.DialogResult = 'Cancel'
$caption = if ($initial.Mount -match '^[A-Za-z]:$') { 'Tạo ổ ' + $initial.Mount } else { 'Đăng nhập' }
$submit = Add-FieldControl Button $caption 399 38 294 138
$submit.BackColor = [Drawing.Color]::FromArgb(8,102,92)
$submit.ForeColor = [Drawing.Color]::White
$submit.FlatStyle = 'Flat'
$submit.DialogResult = 'OK'
$form.AcceptButton = $submit
$form.CancelButton = $cancel
if ($server.Text -and $user.Text) { $form.ActiveControl = $password }
Set-PhotoDriveTaskbar $form.Handle
if ($form.ShowDialog() -eq 'OK') {
    [Console]::WriteLine((@{
        URL=$server.Text
        Username=$user.Text
        Password=$password.Text
        Remember=$remember.Checked
    } | ConvertTo-Json -Compress))
}
$form.Dispose()
