// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.App;

/// <summary>A few made-up files for each server of the demo and for this PC, which can all be used and changed.</summary>
internal static class DemoFiles
{
    public const string Home = @"C:\Users\ada";
    private const string NginxShop = "server {\n    listen 443 ssl;\n    server_name shop.example.com;\n    client_max_body_size 64m;\n    proxy_read_timeout 120s;\n    location / {\n        proxy_pass http://127.0.0.1:3000;\n    }\n}\n";
    private const string Page = "<!doctype html>\n<html lang=\"en\">\n<head>\n  <title>Shop</title>\n  <link rel=\"stylesheet\" href=\"shop.css\">\n</head>\n<body>\n  <h1>Good things</h1>\n</body>\n</html>\n";
    private const string Style = "body {\n  font-family: system-ui, sans-serif;\n  margin: 2rem auto;\n  max-width: 60rem;\n}\n";

    private static MemoryFiles? made;
    public static MemoryFiles All => made ??= Make();
    /// <summary>As it was at first, for the next picture.</summary>
    internal static void Again() => made = null;

    /// <summary>A server that was just added has files, too.</summary>
    internal static void Join(string server) => Fill(All, server, isWindows: false, isReachable: true, "", (days, hour, minute) => At(days, hour, minute));
    private static DateTimeOffset At(int days, int hour = 9, int minute = 30) => new(Demo.Now.Date.AddDays(-days).AddHours(hour).AddMinutes(minute));

    private static MemoryFiles Make()
    {
        var files = new MemoryFiles(() => Demo.Now);
        var logo = Path.Combine(AppContext.BaseDirectory, "Assets", "Fleet.png") is var file && File.Exists(file) ? File.ReadAllBytes(file) : [];

        files.Add("", true, Home);
        void Here(string path, long size = 0, int days = 3, string? text = null, byte[]? content = null) => files.Seed("", $@"{Home}\{path}", size, At(days), text, content);
        foreach (var folder in new[] { "Desktop", "Documents", "Downloads", "Music", "Pictures", "Videos" }) Here(folder + @"\", days: 40);
        Here(@"Desktop\Release 4.12.txt", days: 0, text: "Release 4.12\n\n1. Back up db-01\n2. web-01, look at it\n3. web-02 and web-03\n");
        Here(@"Desktop\site\index.html", days: 1, text: Page);
        Here(@"Desktop\site\shop.css", days: 1, text: Style);
        Here(@"Desktop\site\images\logo.png", days: 12, content: logo);
        Here(@"Desktop\site\images\header.jpg", 842_133, 12);
        Here(@"Documents\Contracts\Hosting 2026.pdf", 318_220, 61);
        Here(@"Documents\Contracts\Hosting 2025.pdf", 301_884, 420);
        Here(@"Documents\Servers.xlsx", 48_310, 5);
        Here(@"Documents\Emergency plan.docx", 91_402, 33);
        Here(@"Documents\notes.md", days: 2, text: "# Notes\n\n- backup-01 did not come back after the restart\n- ask for a larger disk for db-01\n");
        Here(@"Downloads\shop-4.12.tar.gz", 38_400_000, 0);
        Here(@"Downloads\postgresql-2026-12-19.log.gz", 41L << 20, 6);
        Here(@"Downloads\debian-13.2.0-amd64-netinst.iso", 784L << 20, 26);
        Here(@"Pictures\Rack.jpg", 3_204_881, 90);
        files.Seed("", @"C:\Program Files\", at: At(200));
        files.Seed("", @"C:\Windows\", at: At(12));

        foreach (var server in Demo.Servers) Fill(files, server.Name, server.IsWindows, server.Health != Health.Offline, server.Doing, At);
        return files;
    }

    private static void Fill(MemoryFiles files, string name, bool isWindows, bool isReachable, string role, Func<int, int, int, DateTimeOffset> at)
    {
        files.Add(name, isWindows, isWindows ? @"C:\inetpub\logs\LogFiles" : name == "db-01" ? "/var/log/postgresql" : name.StartsWith("web", StringComparison.Ordinal) ? "/srv/shop" : "/", isReachable);
        void Put(string path, long size = 0, int days = 3, string? text = null, string mode = "", int hour = 4, int minute = 12) => files.Seed(name, path, size, at(days, hour, minute), text, null, mode);
        if (isWindows)
        {
            foreach (var folder in new[] { @"C:\Program Files\", @"C:\Program Files (x86)\", @"C:\Users\Administrator\Desktop\", @"C:\Windows\System32\", @"C:\inetpub\temp\" }) Put(folder, days: 90);
            Put(@"C:\inetpub\wwwroot\iisstart.htm", days: 90, text: "<!DOCTYPE html>\r\n<html><body>IIS</body></html>\r\n");
            Put(@"C:\inetpub\wwwroot\web.config", days: 21, text: "<configuration>\r\n  <system.webServer>\r\n    <directoryBrowse enabled=\"false\" />\r\n  </system.webServer>\r\n</configuration>\r\n");
            foreach (var (site, size) in new[] { ("W3SVC1", 48_300_000L), ("W3SVC2", 3_100_000L) }) foreach (var day in new[] { 24, 25, 26 }) Put($@"C:\inetpub\logs\LogFiles\{site}\u_ex2612{day}.log", size - day * 90_000, 27 - day, "#Software: Microsoft Internet Information Services 10.0\r\n#Fields: date time cs-method cs-uri-stem sc-status\r\n2026-12-26 13:41:02 GET / 200\r\n");
            Put(@"C:\inetpub\logs\LogFiles\readme.txt", days: 90, text: "One folder for each site.\r\n");
            return;
        }
        foreach (var folder in new[] { "/bin/", "/boot/", "/dev/", "/home/", "/lib/", "/media/", "/opt/", "/root/", "/run/", "/srv/", "/tmp/", "/usr/", "/var/" }) Put(folder, days: 48);
        files.Seed(name, "/tmp/", at: at(0, 14, 2), mode: "777");
        Put("/etc/hosts", days: 48, text: $"127.0.0.1 localhost\n127.0.1.1 {name}\n");
        Put("/etc/hostname", days: 48, text: name + "\n");
        Put("/etc/fstab", days: 48, text: "UUID=3f2a / ext4 errors=remount-ro 0 1\n");
        Put("/etc/ssh/sshd_config", days: 30, text: "Port 22\nPermitRootLogin prohibit-password\nPasswordAuthentication no\n", mode: "600");
        Put("/etc/ssh/ssh_host_ed25519_key", days: 48, text: "This is only an example.\n", mode: "600");
        Put("/home/deploy/.profile", days: 48, text: "umask 022\n");
        Put("/home/deploy/release.sh", days: 6, text: "#!/bin/sh\nset -e\ntar xzf shop.tar.gz -C /srv/shop\nsystemctl reload nginx\n", mode: "755");
        Put("/var/log/syslog", 18_400_000, 0, hour: 14, minute: 40, text: "Dec 26 14:40:51 " + name + " systemd[1]: Started Daily apt activities.\n");
        Put("/var/log/auth.log", 912_000, 0, hour: 14, minute: 38, text: "Dec 26 14:38:12 " + name + " sshd[812]: Accepted publickey for root\n", mode: "640");
        if (name == "db-01")
        {
            // Log statements of a whole week that nobody has switched off again.
            long[] sizes = [11_800, 12_100, 12_400, 12_200, 12_600, 1_900];
            foreach (var (i, size) in sizes.Index()) Put($"/var/log/postgresql/postgresql-2026-12-{21 + i}.log", size << 20, 5 - i, text: "14:40:51  checkpoint complete: wrote 1204 buffers\n14:41:02  automatic vacuum of table shop.orders\n", mode: "640", hour: i == 5 ? 14 : 23, minute: i == 5 ? 41 : 59);
            foreach (var (i, size) in new[] { 39L, 40, 41, 38 }.Index()) Put($"/var/log/postgresql/postgresql-2026-12-{17 + i}.log.gz", size << 20, 8 - i, mode: "640", hour: 0, minute: 10);
            Put("/etc/postgresql/18/main/postgresql.conf", days: 5, text: "max_connections = 200\nshared_buffers = 8GB\nlog_statement = 'all'\n");
            Put("/etc/postgresql/18/main/pg_hba.conf", days: 48, text: "host all all 10.0.0.0/8 scram-sha-256\n", mode: "640");
            Put("/var/lib/postgresql/18/main/", days: 48, mode: "700");
            Put("/var/backups/shop-2026-12-25.dump", 6_400L << 20, 1);
            return;
        }
        if (!name.StartsWith("web", StringComparison.Ordinal)) { if (role.Length > 0) Put("/opt/readme.txt", days: 48, text: role + "\n"); return; }
        Put("/etc/nginx/nginx.conf", days: 20, text: "worker_processes auto;\nevents { worker_connections 1024; }\nhttp { include /etc/nginx/conf.d/*.conf; }\n");
        Put("/etc/nginx/conf.d/shop.conf", days: 0, text: NginxShop);
        Put("/srv/shop/index.html", days: 4, text: Page);
        Put("/srv/shop/shop.css", days: 4, text: Style);
        Put("/srv/shop/images/header.jpg", 842_133, 12);
        Put("/srv/shop/images/logo.svg", days: 12, text: "<svg xmlns=\"http://www.w3.org/2000/svg\" viewBox=\"0 0 10 10\"><circle cx=\"5\" cy=\"5\" r=\"4\"/></svg>\n");
        Put("/srv/shop/uploads/", days: 0);
        Put("/srv/shop/robots.txt", days: 60, text: "User-agent: *\nAllow: /\n");
        Put("/srv/shop/.env", days: 12, text: "PORT=3000\n", mode: "600");
        files.Seed(name, "/srv/shop/release-4.11.tar.gz", 36_100_000, at(40, 10, 5), packed: [("CHANGES.md", "# 4.11\n\nFaster search.\n"), ("version.txt", "4.11\n")]);
        Put("/var/log/nginx/access.log", 204_800_000, 0, hour: 14, minute: 41, text: "10.0.0.8 - - [26/Dec/2026:14:41:02 +0000] \"GET / HTTP/2.0\" 200 1893\n");
        Put("/var/log/nginx/error.log", 12_040, 0, hour: 11, minute: 2, text: "2026/12/26 11:02:41 [warn] upstream response is buffered to a temporary file\n");
    }
}
