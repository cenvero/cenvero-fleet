// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.Globalization;
using Fleet.App.Controls;

namespace Fleet.App.Views;

/// <summary>Ports of this PC that lead to something only a server can reach.</summary>
public sealed partial class TunnelsPage : FeaturePart
{
    private readonly ContentControl above = new() { HorizontalContentAlignment = HorizontalAlignment.Stretch, IsTabStop = false };
    /// <summary>What listens on the servers, as far as it was asked: whether a browser can open it.</summary>
    private readonly Dictionary<string, IReadOnlyList<Feature.Listener>> known = [];
    private readonly HashSet<string> asked = [];
    private string shown = "";

    public TunnelsPage() : base("Tunnels", new(
        new("name", "Name", 140, 0.6, sorts: false), new("here", "On this PC", 126, 0.1, sorts: false), new("leads", "Leads to", 130, 0.3, leaves: 2, sorts: false),
        new("since", "Open for", 100, 1.2, leaves: 1, sorts: false), new("traffic", "Traffic", 70, right: true, leaves: 3, sorts: false), new("act", "", 74, right: true, sorts: false)), "tunnels")
    {
        Sheet.Above = above;
        Sheet.Empty = Bars.Beginning("No tunnels", "Reach something that only a server can reach, such as its database, from this PC. Only this PC can use it");
        Sheet.Menu = id => Features.Tunnels.FirstOrDefault(t => t.Id == id) is { } item ? Menu(item) : null;
    }

    public override string? New => "New tunnel";
    protected override string? First => Features.Tunnels.FirstOrDefault()?.Id;

    public override void Come(object? what, bool isNew)
    {
        base.Come(what, isNew);
        if (isNew && what is string server) Begin(server);
    }

    public override void Make() => Begin("");
    public override void Redraw() { shown = ""; base.Redraw(); }

    /// <summary>A form for a new one, to this server if one is named.</summary>
    public void Begin(string server) => Fill(new TunnelForm(server.Length > 0 ? server : (Model.Servers.FirstOrDefault(s => s.Health != Health.Offline && s.HasTunnels) ?? Model.Servers.FirstOrDefault(s => s.Health != Health.Offline))?.Name ?? "", id => Close(id)));

    protected override void Show()
    {
        var tunnels = Features.Tunnels;
        var head = $"{tunnels.Count} {IsMaking} {Model.Servers.Count > 0}";
        if (head != shown)
        {
            shown = head;
            var act = Pane.Act("New tunnel", null, Make);
            act.IsEnabled = Model.Servers.Count > 0;
            above.Content = Bars.Head("Tunnels", tunnels.Count > 0 ? $"{tunnels.Count}" : "", act);
        }
        Sheet.Show([.. tunnels.Select(Row)]);
        foreach (var server in tunnels.Where(t => t.IsOpen).Select(t => t.Server)) Ask(server);
    }

    /// <summary>Looks once what listens there, to know whether a browser can open it.</summary>
    private async void Ask(string server)
    {
        if (Model.IsDemo || Model.Client is not { } client || !asked.Add(server)) return;
        try { known[server] = (await client.Listeners(server)).Services ?? []; ShowDetails(); }
        catch (FleetError) { /* then there is no such button */ }
    }

    private bool IsWeb(Feature.Tunnel item) => known.GetValueOrDefault(item.Server)?.Any(l => l.Port == item.Port && l.Web) ?? Model.IsDemo && item.Port == 80;

    private static string State(Feature.Tunnel item) => item.Error ?? item.State switch { "closed" => item.Keep ? "Closed, opens after a restart" : "Closed", "connecting" => "Connecting", "failed" => "Failed", _ => "" };

    private SheetRow Row(Feature.Tunnel item)
    {
        var bad = item.State == "failed";
        var since = item.IsOpen && item.Since is { } at ? Wording.Span(Model.Now - at) : "";
        var state = State(item);
        return new(item.Id, $"{item.Name} {item.Address} {item.Server}:{item.Port} {item.State} {since} {item.Traffic} {state}", $"{item.Name}, {item.Address} leads to {item.Server}, port {item.Port}. {(item.IsOpen ? $"Open for {since}" : state)}", () =>
        {
            var act = Pane.Act(item.IsActive ? "Stop" : "Remove", null, () => End(item), "BareButton");
            (act.HorizontalAlignment, act.VerticalAlignment, act.Margin) = (HorizontalAlignment.Right, VerticalAlignment.Center, new Thickness(0, 0, -11, 0));
            AutomationProperties.SetName(act, $"{(item.IsActive ? "Stop" : "Remove")} {item.Name}");
            return
            [
                Cell.Named(bad ? new StatusSign { Health = Health.Offline } : new StatusSign { Health = item.IsOpen ? Health.Ok : Health.Pending }, item.Name),
                Cell.Text(item.Address, "InkText", code: true), Cell.Text($"{item.Server}:{item.Port}", code: true),
                item.IsOpen && state.Length == 0 ? Cell.Text(since, "InkText3") : Cell.Text(state.Split(',')[0], bad ? "InkRed" : item.IsOpen ? "InkAmber" : "InkText3"),
                Cell.Text(item.IsOpen ? Numbers.Bytes(item.Traffic) : "", right: true), act,
            ];
        });
    }

    private void End(Feature.Tunnel item) => Model.Attempt(async () =>
    {
        if (Model.Client is not { } client) return;
        await (item.IsActive ? client.CloseTunnel(item.Id) : client.ForgetTunnel(item.Id));
        await Features.Refresh(["tunnels"]);
    });

    private void Again(Feature.Tunnel item) => Model.Attempt(async () =>
    {
        if (Model.Client is not { } client) return;
        await client.OpenTunnel(new(item.Name, item.Server, item.Host, item.Port, item.LocalPort, item.Keep));
        await Features.Refresh(["tunnels"]);
    });

    private async void Browse(Feature.Tunnel item) => await Windows.System.Launcher.LaunchUriAsync(new Uri($"{(item.Port == 443 ? "https" : "http")}://{item.Address}"));

    private MenuFlyout Menu(Feature.Tunnel item)
    {
        var menu = new MenuFlyout();
        void Add(string text, Action action) { var entry = new MenuFlyoutItem { Text = text }; entry.Click += (_, _) => action(); menu.Items.Add(entry); }
        if (item.IsActive) Add("Copy the address", () => { var data = new Windows.ApplicationModel.DataTransfer.DataPackage(); data.SetText(item.Address); Windows.ApplicationModel.DataTransfer.Clipboard.SetContent(data); });
        if (item.IsOpen && IsWeb(item)) Add("Open in the browser", () => Browse(item));
        if (!item.IsActive) Add("Open again", () => Again(item));
        Add(item.IsActive ? "Stop" : "Remove", () => End(item));
        return menu;
    }

    protected override (string, string, Func<IEnumerable<UIElement?>>) About(string? picked)
    {
        if (Features.Tunnels.FirstOrDefault(t => t.Id == picked) is not { } item) return ("", "none", () => []);
        var words = item.IsOpen ? item.Error ?? $"Whatever connects to {item.Address} on this PC arrives at {item.Server}" : item.Error ?? (item.State == "connecting" ? $"Fleet tries to reach {item.Server}" : "It is closed");
        return (item.Id, $"{item} {IsWeb(item)}", () =>
        [
            new StackPanel
            {
                Margin = new Thickness(0, 0, 0, 18),
                Children =
                {
                    Pane.Title(item.Name), Pane.Words(words, item.State == "failed" ? "InkRed" : "InkText2"),
                    Pane.Acts(item.IsActive ? Inputs.Copy(item.Address, "Copy the address") : Pane.Act("Open again", null, () => Again(item)), item.IsOpen && IsWeb(item) ? Pane.Act("Open in the browser", null, () => Browse(item)) : null),
                },
            },
            Pane.Part("The way", Pane.Pairs([("On this PC", item.Address, true), ("Through", item.Server, false), ("Leads to", $"{item.Host}:{item.Port}", true)])),
            Pane.Part("Use", Pane.Pairs(
            [
                ("Connections", item.Connections is { } count ? $"{count} now" : "", false), ("Sent", item.Sent is { } sent ? Numbers.Bytes(sent) : "", false), ("Received", item.Received is { } received ? Numbers.Bytes(received) : "", false),
                ("Restart", item.Keep ? "Opens again after it" : "Stays closed after it", false),
            ])),
        ]);
    }
}

/// <summary>What a tunnel shall lead to: one of the things that listen on a server, or a port one knows.</summary>
internal sealed partial class TunnelForm : UserControl, IDrawn
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly Action<string?> done;
    private readonly StackPanel services = new();
    private readonly Note problem = new(ink: "InkRed"), wrong = new(ink: "InkAmber", above: 5), cannot = new(ink: "InkAmber", above: 14);
    private readonly TextBlock listening = new() { Style = Paint.Style("Label"), Margin = new Thickness(0, 14, 0, 5) };
    private readonly TextBox port, local, name;
    private readonly StackPanel options;
    private readonly Button open;
    private readonly Sending status = new();
    private IReadOnlyList<Feature.Listener>? found;
    private string server;
    private bool keep, isManual;
    private int asking;

    public TunnelForm(string server, Action<string?> done)
    {
        (this.server, this.done) = (server, done);
        port = Fields.Text("", _ => Check(), "Port on the server", "5432", isCode: true);
        local = Fields.Text("", _ => Check(), "Port on this PC", "Automatic", isCode: true);
        name = Fields.Text("", _ => { }, "Name");
        port.Visibility = Visibility.Collapsed;
        port.Margin = new Thickness(0, 5, 0, 0);
        options = new StackPanel { Spacing = 8, Children = { Pane.Field("Name", name), new StackPanel { Orientation = Orientation.Horizontal, Spacing = 4, Children = { Pane.Act("Use another port", null, Manual, "BareButton"), Pane.Act("Look again", null, () => Look(again: true), "BareButton") } } } };
        open = Pane.Act("Open tunnel", null, Open, main.PrimaryStyle);
        Content = new StackPanel
        {
            Children =
            {
                Pane.Title("New tunnel"), Inputs.About("A port on this PC that leads to something only the server can reach"),
                Pane.Field("Server", Inputs.Server(server, chosen => { this.server = chosen; isManual = false; port.Text = local.Text = ""; Look(); }), above: 14),
                cannot, listening, new ScrollViewer { MaxHeight = 246, Content = services }, problem, port,
                new Expander { Header = "Options", Content = options, Margin = new Thickness(0, 8, 0, 0), HorizontalAlignment = HorizontalAlignment.Stretch, HorizontalContentAlignment = HorizontalAlignment.Stretch },
                Pane.Field("Port on this PC", local, above: 14), wrong,
                new Border { Margin = new Thickness(0, 10, 0, 0), Child = Inputs.Tick("Open again after a restart", false, on => keep = on) },
                Pane.Acts(open, Pane.Act("Cancel", null, () => done(null), "BareButton")), status,
            },
        };
        Look();
        Check();
    }

    public void Redraw() => Show();

    /// <summary>Fleet cannot reach a server that connects by itself, and so a tunnel cannot either.</summary>
    private bool IsReachable => main.Model.Server(server) is not { HasTunnels: false };
    private int Port => int.TryParse(port.Text, NumberStyles.None, CultureInfo.InvariantCulture, out var number) ? number : 0;
    private int Local => local.Text.Trim().Length == 0 ? 0 : int.TryParse(local.Text, NumberStyles.None, CultureInfo.InvariantCulture, out var number) ? number : -1;
    private Feature.Listener? Chosen => isManual ? null : found?.FirstOrDefault(l => l.Port == Port);
    private string Called => Chosen?.What is { } what && what != "Service" ? what : $"Port {Port}";

    /// <summary>Asks the server what listens on it.</summary>
    private async void Look(bool again = false)
    {
        var mine = ++asking;
        (found, problem.Text) = (null, "");
        Show();
        Check();
        if (server.Length == 0 || !IsReachable) return;
        try
        {
            IReadOnlyList<Feature.Listener> now;
            if (main.Model.IsDemo) now = server == Demo.Servers[0].Name ? DemoFeatures.Listeners : [];
            else if (main.Model.Client is { } client)
            {
                var answer = await client.Listeners(server, again);
                // The first answer can still be on its way.
                for (var tries = 0; answer is { Refreshing: true, Services: null or { Count: 0 } } && tries < 12 && mine == asking; tries++) { await Task.Delay(500); answer = await client.Listeners(server); }
                if (mine == asking) problem.Text = answer.Error ?? "";
                now = answer.Services ?? [];
            }
            else return;
            if (mine != asking) return;
            found = now;
        }
        catch (FleetError refused) { if (mine != asking) return; (found, problem.Text) = ([], refused.Message); }
        if (!isManual && port.Text.Length == 0 && found.Count > 0) Pick(found[0]);
        Show();
    }

    private void Show()
    {
        cannot.Text = IsReachable ? "" : $"{server} connects to Fleet by itself. A tunnel needs a server that Fleet can connect to";
        listening.Visibility = IsReachable ? Visibility.Visible : Visibility.Collapsed;
        listening.Text = server.Length > 0 ? $"Listening on {server}" : "Port on the server";
        services.Children.Clear();
        if (found is null && server.Length > 0 && IsReachable) services.Children.Add(Inputs.About("Looking for services"));
        foreach (var item in found ?? [])
        {
            var isIt = Chosen == item;
            var number = new TextBlock { Text = $"{item.Port}", Style = Paint.Style("Code"), Margin = new Thickness(0, 3, 0, 0), VerticalAlignment = VerticalAlignment.Center };
            var what = new TextBlock { Text = item.What, Style = Paint.Style("Plain"), Foreground = Paint.Brush(isIt ? "InkText" : "InkText2"), VerticalAlignment = VerticalAlignment.Center };
            Grid.SetColumn(what, 1);
            var line = new Button
            {
                Style = Paint.Style("QuietButton"), Height = 30, Padding = new Thickness(9, 0, 9, 0), HorizontalAlignment = HorizontalAlignment.Stretch, HorizontalContentAlignment = HorizontalAlignment.Stretch,
                Content = new Grid { ColumnDefinitions = { new ColumnDefinition { Width = new GridLength(52) }, new ColumnDefinition() }, Children = { number, what } },
            };
            if (isIt) line.Background = Paint.Brush("RowChosen");
            AutomationProperties.SetName(line, $"{item.What}, port {item.Port}");
            AutomationProperties.SetItemStatus(line, isIt ? "Chosen" : "");
            line.Click += (_, _) => Pick(item);
            services.Children.Add(line);
        }
        port.Visibility = IsReachable && (isManual || found is { Count: 0 }) ? Visibility.Visible : Visibility.Collapsed;
        name.PlaceholderText = Port > 0 ? Called : "Database";
    }

    private void Pick(Feature.Listener item)
    {
        isManual = false;
        port.Text = $"{item.Port}";
        // Easy to remember, and seldom taken by something else.
        local.Text = item.Port < 55536 ? $"{item.Port + 10000}" : "";
        Show();
    }

    private void Manual()
    {
        isManual = true;
        port.Text = local.Text = "";
        Show();
        port.Focus(FocusState.Programmatic);
    }

    private void Check()
    {
        var good = Port is > 0 and < 65536 && Local is >= 0 and < 65536;
        wrong.Text = !good && port.Text.Length > 0 ? "Choose a port from 1 to 65535" : "";
        open.IsEnabled = good && server.Length > 0 && IsReachable;
    }

    private async void Open()
    {
        var order = new Feature.NewTunnel(name.Text.Trim() is { Length: > 0 } own ? own : Called, server, Chosen?.Host is { Length: > 0 } host ? host : "localhost", Port, Local, keep);
        Feature.Tunnel? made = null;
        if (!await status.Send(this, async (client, _) => { made = await client.OpenTunnel(order); await main.Model.Features.Refresh(["tunnels"]); })) return;
        if (made is { IsOpen: true }) main.Model.Notice = new($"Open on {made.Address}");
        done(made?.Id);
    }
}
