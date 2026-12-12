$ErrorActionPreference = 'Stop'
[Console]::InputEncoding = [Console]::OutputEncoding = [Text.UTF8Encoding]::new($false)
$ui = [Console]::ReadLine() | ConvertFrom-Json
Add-Type -AssemblyName PresentationFramework
Add-Type -AssemblyName System.Windows.Forms
Add-Type -AssemblyName System.Drawing
[Windows.Forms.Application]::EnableVisualStyles()
$owner = [Diagnostics.Process]::GetProcessById($ui.Owner)
$stream = [IO.MemoryStream]::new([Convert]::FromBase64String($ui.Icon))
$tray = [Windows.Forms.NotifyIcon]::new()
$menu = [Windows.Forms.ContextMenuStrip]::new()
$watch = [Windows.Threading.DispatcherTimer]::new()
try {
    $tray.Icon = [Drawing.Icon]::new($stream,[Windows.Forms.SystemInformation]::SmallIconSize)
    $tray.Text = 'PhotoDrive ' + $ui.Version + ' · Đang chạy nền'
    $window = [Windows.Markup.XamlReader]::Parse($ui.Layout)
    $window.FindName('WinFspLink').add_Click({ Start-Process 'https://github.com/winfsp/winfsp' })
    $window.FindName('LicenseLink').add_Click({ Start-Process 'https://github.com/phongngo053/PhotoDrive/blob/main/LICENSE' })
    $window.Icon = [Windows.Interop.Imaging]::CreateBitmapSourceFromHIcon($tray.Icon.Handle,[Windows.Int32Rect]::Empty,[Windows.Media.Imaging.BitmapSizeOptions]::FromEmptyOptions())
    $status = if ($ui.Offline) { 'Ngoại tuyến' } elseif ($ui.Writable) { 'Cho phép ghi' } else { 'Chỉ đọc' }
    $window.FindName('Drive').Text = $ui.Mount + '  ·  ' + $status
    $choices = $window.FindName('Choices')
    $notice = $window.FindName('Notice')
    $modes = @(
        @{Key='Balanced'; Glyph=[char]0xE80F; Label='Dùng hằng ngày'; Hint='Xem ảnh và video. Chọn nếu bạn chưa chắc.'}
        @{Key='Photographer'; Glyph=[char]0xE722; Label='Xem và chỉnh ảnh'; Hint='Lướt nhanh giữa nhiều ảnh chất lượng cao.'}
        @{Key='Video Editor'; Glyph=[char]0xE714; Label='Dựng video'; Hint='Xem trước và tua video khi dựng phim.'}
        @{Key='Low Resource'; Glyph=[char]0xE770; Label='Tiết kiệm bộ nhớ'; Hint='Phù hợp nếu máy thường bị chậm.'}
    )
    foreach ($mode in $modes) {
        $choice = [Windows.Controls.RadioButton]::new()
        $choice.DataContext = [pscustomobject]$mode
        [Windows.Automation.AutomationProperties]::SetName($choice, $mode.Label + '. ' + $mode.Hint)
        [void]$choices.Children.Add($choice)
    }
    $open = {
        foreach ($item in $choices.Children) {
            $item.IsChecked = $item.DataContext.Key -eq $ui.Mode
        }
        $window.Show()
        [void]$window.Activate()
    }
    $window.add_Closing({param($sender,$eventArgs)
        $eventArgs.Cancel = $true
        $window.Hide()
    })
    $window.add_KeyDown({if ($_.Key -eq 'Escape') { $window.Hide() }})
    $window.FindName('Apply').add_Click({
        $selected = $choices.Children | Where-Object IsChecked
        if (!$selected) { return }
        [Console]::WriteLine('mode:' + $selected.DataContext.Key)
        if ([Console]::ReadLine() -eq 'ok') {
            $ui.Mode = $selected.DataContext.Key
            $notice.Text = 'Bạn có thể đổi chế độ từ biểu tượng PhotoDrive.'
            $window.Hide()
        } else {
            $notice.Text = 'Chưa lưu được chế độ. Vui lòng thử lại.'
        }
    })
    $tray.add_MouseClick({param($sender,$eventArgs)
        if ($eventArgs.Button -eq 'Left') { & $open }
    })
    $menu.Items.Add('Chọn chế độ').add_Click($open)
    if ($ui.Updates) {
        $menu.Items.Add('Kiểm tra cập nhật').add_Click({ [Console]::WriteLine('update') })
    }
    if ($ui.Tools) {
        $menu.Items.Add('Album và đồng bộ (web)').add_Click({ Start-Process $ui.Tools })
    }
    $menu.Items.Add('Tháo ổ và thoát').add_Click({ [Console]::WriteLine('unmount') })
    $tray.ContextMenuStrip = $menu
    $watch.Interval = [TimeSpan]::FromSeconds(1)
    $watch.add_Tick({ if ($owner.HasExited) { $window.Dispatcher.InvokeShutdown() } })
    $watch.Start()
    $tray.Visible = $true
    [Console]::WriteLine('ready')
    & $open
    [Windows.Threading.Dispatcher]::Run()
} finally {
    $watch.Stop()
    $tray.Dispose()
    $menu.Dispose()
    $stream.Dispose()
}

