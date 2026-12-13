# PhotoDrive

PhotoDrive đưa [TeleCloud](https://github.com/dabeecao/telecloud-go) lên Windows dưới dạng ổ đĩa ảo `P:\`.

Bạn có thể mở ảnh và video trong File Explorer mà không cần tải cả album về máy. PhotoDrive tải dữ liệu khi cần và lưu tạm trên RAM và SSD để mở lại nhanh hơn.

## Cách dùng trên Windows x64

1. Tải [PhotoDrive.exe](https://github.com/phongngo053/PhotoDrive/releases/latest/download/PhotoDrive.exe) và lưu ở thư mục bạn có quyền ghi.
2. Nhấp đúp vào `PhotoDrive.exe` để mở ứng dụng mà không bật cửa sổ dòng lệnh. Nếu máy chưa có WinFsp, xác nhận cài đặt một lần và cấp quyền quản trị khi Windows yêu cầu. Bộ cài có sẵn trong PhotoDrive.
3. Nhập địa chỉ HTTPS của máy chủ TeleCloud, tên tài khoản và mật khẩu. Chọn **Tạo ổ P:** rồi mở ổ trong File Explorer.

Từ v0.2.5, ổ trực tuyến mặc định cho phép **Ghi và xóa tệp**. Nếu bạn chỉ muốn xem tệp, hãy mở bằng lệnh `PhotoDrive.exe -desktop -writeback=false`. Nếu `P:` đã được sử dụng, PhotoDrive giữ nguyên ổ hiện tại. Bạn có thể chọn ký tự khác bằng lệnh `PhotoDrive.exe -desktop -mount R:` khi ổ R còn trống.

Để tháo ổ, nhấp chuột phải vào biểu tượng PhotoDrive ở khay hệ thống và chọn **Tháo ổ và thoát**.

## Ghi, đồng bộ và xóa tệp

Bạn có thể tạo thư mục, sao chép và sửa tệp trong File Explorer. PhotoDrive lưu thay đổi trên máy và tự tải tệp lên khi bạn đóng tệp. Tệp trống chỉ lưu trên máy. Nhấp vào biểu tượng PhotoDrive ở khay hệ thống để xem có tệp nào đang chờ hoặc gặp lỗi đồng bộ.

- Nhấn **Delete** để chuyển tệp trên đám mây vào **Thùng rác TeleCloud**. Bạn có thể khôi phục tệp từ đó. Các chỉnh sửa chưa đồng bộ sẽ mất khi xóa.
- **Tệp chỉ có trên máy sẽ bị xóa khỏi máy và hàng đợi đồng bộ mà không có bản trong thùng rác TeleCloud.**
- Hãy chờ tải lên và xác minh xong trước khi xóa. Nếu tệp vẫn hiện sau khi làm mới thư mục, hãy kiểm tra kết nối, quyền của tài khoản và phiên bản tệp trên TeleCloud.
- Ổ ngoại tuyến, ổ chỉ đọc và tệp đã ghim không cho phép xóa. PhotoDrive chưa hỗ trợ xóa thư mục. Khi xóa cả thư mục, Explorer có thể xóa từng tệp bên trong trước.

Khi mở lại ổ có quyền ghi, PhotoDrive tiếp tục các lượt tải lên còn chờ. Tránh sửa cùng một tệp trên nhiều thiết bị cùng lúc. Một số ứng dụng cần đổi tên hoặc thay thế tệp trên đám mây khi lưu và có thể gặp lỗi.

## Khởi động cùng Windows

Trên ổ trực tuyến, nhấp vào biểu tượng PhotoDrive ở khay hệ thống rồi chọn **Khởi động cùng Windows**. Tùy chọn này mặc định tắt và lưu chế độ truy cập hiện tại cho người dùng Windows đang đăng nhập. Bỏ chọn để tắt.

Ở lần đăng nhập Windows tiếp theo, PhotoDrive dùng tài khoản TeleCloud đã lưu gần nhất, kết nối lại đúng ký tự ổ đĩa và chạy dưới khay hệ thống. Nếu chưa lưu thông tin đăng nhập hoặc không thể kết nối, ứng dụng mở cửa sổ đăng nhập. Muốn tự kết nối, chọn **Lưu thông tin đăng nhập trên máy này** khi đăng nhập TeleCloud.

Giữ nguyên vị trí của `PhotoDrive.exe`. Nếu chuyển tệp, hãy mở từ thư mục mới rồi bật lại tùy chọn. Chỉ một ổ có thể tự mở. Khi ổ đang chạy, mở lại PhotoDrive từ biểu tượng đã ghim trên thanh tác vụ để xem hoặc đổi chế độ.

## Cập nhật

Nếu đang dùng v0.1, hãy tháo ổ, thoát PhotoDrive và thay file EXE cũ bằng bản mới.

Khi dùng ổ trực tuyến, ứng dụng kiểm tra bản ổn định mới nhất trên GitHub sau khi mở và mỗi 24 giờ. Bạn cũng có thể chọn **Kiểm tra cập nhật** ở khay hệ thống. Yêu cầu kiểm tra không kèm thông tin đăng nhập TeleCloud.

Khi có bản mới, chọn **Để sau** để tiếp tục làm việc. Để nâng cấp, đóng các tệp đang mở trên ổ rồi chọn **Cài đặt**. PhotoDrive tải file EXE, kiểm tra kích thước và SHA-256 từ GitHub, tháo ổ và mở lại ứng dụng. Bạn có thể cần đăng nhập lại. Chế độ ngoại tuyến không tự kiểm tra cập nhật.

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
