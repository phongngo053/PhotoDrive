# PhotoDrive

PhotoDrive đưa [TeleCloud](https://github.com/dabeecao/telecloud-go) lên Windows dưới dạng ổ đĩa ảo `P:\`.

Mình làm PhotoDrive để có thể mở ảnh và video ngay trong File Explorer mà không phải tải cả album về máy. Ứng dụng tải dữ liệu khi cần và lưu tạm trên RAM và SSD để mở lại nhanh hơn.

## Cách dùng

1. Cài [WinFsp](https://winfsp.dev/rel/) trên Windows 64-bit và đảm bảo ổ `P:` còn trống.
2. Tải `PhotoDrive.exe` từ [bản phát hành mới nhất](https://github.com/phongngo053/PhotoDrive/releases/latest).
3. Mở ứng dụng, nhập địa chỉ HTTPS và tài khoản máy chủ TeleCloud của bạn. Đăng nhập rồi mở ổ `P:\` trong File Explorer.

Mặc định ổ đĩa chỉ cho phép đọc. Để tháo ổ, nhấp chuột phải vào biểu tượng PhotoDrive ở khay hệ thống và chọn **Tháo ổ và thoát**.

## Tự biên dịch

Dùng Go 1.25 trên Windows PowerShell.

```powershell
$env:CGO_ENABLED = "0"
go build -trimpath -o PhotoDrive.exe ./cmd/photodrive
```
