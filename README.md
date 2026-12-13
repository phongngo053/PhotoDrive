# PhotoDrive

PhotoDrive đưa [TeleCloud](https://github.com/dabeecao/telecloud-go) lên Windows dưới dạng ổ đĩa ảo `P:\`.

Bạn có thể mở ảnh và video trong File Explorer mà không cần tải cả album về máy. PhotoDrive tải dữ liệu khi cần và lưu tạm trên RAM và SSD để mở lại nhanh hơn.

## Cách dùng trên Windows x64

1. Tải [PhotoDrive.exe](https://github.com/phongngo053/PhotoDrive/releases/latest/download/PhotoDrive.exe) và lưu ở thư mục bạn có quyền ghi.
2. Nhấp đúp vào `PhotoDrive.exe` để mở ứng dụng mà không bật cửa sổ dòng lệnh. Nếu máy chưa có WinFsp, xác nhận cài đặt một lần và cấp quyền quản trị khi Windows yêu cầu. Bộ cài có sẵn trong PhotoDrive.
3. Nhập địa chỉ HTTPS của máy chủ TeleCloud, tên tài khoản và mật khẩu. Chọn **Tạo ổ P:** rồi mở ổ trong File Explorer.

Ổ đĩa mặc định chỉ cho phép đọc. Nếu `P:` đã được sử dụng, PhotoDrive giữ nguyên ổ hiện tại. Bạn có thể chọn ký tự khác bằng lệnh `PhotoDrive.exe -desktop -mount R:` khi ổ R còn trống.

Để tháo ổ, nhấp chuột phải vào biểu tượng PhotoDrive ở khay hệ thống và chọn **Tháo ổ và thoát**.

## Khởi động cùng Windows

Trên ổ chỉ đọc có kết nối mạng, nhấp vào biểu tượng PhotoDrive ở khay hệ thống rồi chọn **Khởi động cùng Windows**. Tùy chọn này mặc định tắt và được lưu ngay cho người dùng Windows hiện tại. Bỏ chọn để tắt.

Ở lần đăng nhập Windows tiếp theo, PhotoDrive dùng tài khoản TeleCloud đã lưu gần nhất, kết nối lại đúng ký tự ổ đĩa và chạy dưới khay hệ thống. Nếu chưa lưu thông tin đăng nhập hoặc không thể kết nối, ứng dụng mở cửa sổ đăng nhập. Muốn tự kết nối, chọn **Lưu thông tin đăng nhập trên máy này** khi đăng nhập TeleCloud.

Giữ nguyên vị trí của `PhotoDrive.exe`. Nếu chuyển tệp, hãy mở từ thư mục mới rồi bật lại tùy chọn. Chỉ một ổ có thể tự mở. Khi ổ đang chạy, mở lại PhotoDrive từ biểu tượng đã ghim trên thanh tác vụ để xem hoặc đổi chế độ.

## Cập nhật

Nếu đang dùng v0.1, hãy tháo ổ, thoát PhotoDrive và thay file EXE cũ bằng bản mới.

Từ v0.2, khi dùng ổ chỉ đọc có kết nối mạng, ứng dụng kiểm tra bản ổn định mới nhất trên GitHub sau khi mở và mỗi 24 giờ. Bạn cũng có thể chọn **Kiểm tra cập nhật** ở khay hệ thống. Yêu cầu kiểm tra không kèm thông tin đăng nhập TeleCloud.

Khi có bản mới, chọn **Để sau** để tiếp tục làm việc. Để nâng cấp, đóng các tệp đang mở trên ổ rồi chọn **Cài đặt**. PhotoDrive tải file EXE, kiểm tra kích thước và SHA-256 từ GitHub, tháo ổ và mở lại ứng dụng. Bạn có thể cần đăng nhập lại. Chế độ ngoại tuyến và chế độ ghi thử nghiệm không tự kiểm tra cập nhật.

## Tự biên dịch

Dùng Go 1.25 và MinGW windres trên Windows x64. Chạy trong PowerShell tại thư mục dự án.

```powershell
.\build-photodrive.ps1
$env:CGO_ENABLED = "0"
go test -tags winfsp_bundle ./...
```

Script tải [WinFsp 2.2.26323](https://github.com/winfsp/winfsp/releases/tag/v2.2), xác minh chữ ký số và SHA-256 trước khi đóng gói. Có thể dùng tham số `-Installer` để chỉ định đường dẫn đến bộ cài MSI đã tải. Lệnh `go build` thông thường dành cho phát triển, cần WinFsp có sẵn trên máy và không bật tự cập nhật.

## Giấy phép

PhotoDrive được phát hành theo [GNU GPL phiên bản 3](LICENSE) (GPL-3.0-only).

[WinFsp - Windows File System Proxy, Copyright (C) Bill Zissimopoulos](https://github.com/winfsp/winfsp). Bộ cài WinFsp được giữ nguyên theo [giấy phép của WinFsp](https://github.com/winfsp/winfsp/blob/v2.2/License.txt).
