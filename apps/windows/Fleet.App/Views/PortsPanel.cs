// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;
using System.Globalization;
using Fleet.App.Controls;

namespace Fleet.App.Views;

/// <summary>What others can reach on a server, and what only the server itself can. Every change goes back by itself; the bar on top asks whether to keep it.</summary>
public sealed partial class PortsPanel : UserControl, IDrawn
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly string server;
    private readonly CancellationToken left;
    private readonly StackPanel list = new();
    private readonly Sending status = new() { Margin = new Thickness(32, 0, 32, 10) };
    private Feature.PortsReport? report;
    private List<string> rules = [];
    private string problem = "", shown = "-";
    private int asking;

    public PortsPanel(string server, CancellationToken left)
    {
        (this.server, this.left) = (server, left);
        Content = new ScrollViewer { Style = Paint.Style("PageScroller"), Content = list };
        main.Model.Features.PropertyChanged += Changed;
        left.Register(() => main.Model.Features.PropertyChanged -= Changed);
        Show();
        Read(again: false);
    }

    public void Redraw() { shown = "-"; Show(); }
    private void Changed(object? sender, PropertyChangedEventArgs args) { if (args.PropertyName is "ports" or "guards") Read(again: false); }

    internal async void Read(bool again)
    {
        var mine = ++asking;
        if (main.Model.IsDemo) { (report, rules) = (DemoFeatures.Ports, DemoFeatures.Ports.Rules ?? []); Show(); return; }
        if (main.Model.Client is not { } client) return;
        try
        {
            var now = await client.Ports(server, again, left);
            // What is asked in the background is told by the events, but not for ever.
            for (var tries = 0; now is { Refreshing: true, Ports: null or { Count: 0 }, Error: null or "" } && tries < 20 && mine == asking; tries++) { await Task.Delay(500, left); now = await client.Ports(server, stop: left); }
            if (mine != asking) return;
            (report, problem) = (now, now.Error ?? "");
            if (!string.IsNullOrEmpty(now.Firewall?.Kind)) try { rules = await client.FirewallRules(server, left); } catch (FleetError) { rules = []; }
        }
        catch (OperationCanceledException) { return; }
        catch (FleetError refused) { if (mine != asking) return; problem = refused.Message; }
        Show();
    }

    private void Show()
    {
        var now = report is null ? $"none {problem}" : $"{problem} {report.Firewall} {string.Join('|', report.Ports ?? [])} {string.Join('\n', rules)}";
        if (now == shown) return;
        shown = now;
        list.Children.Clear();
        list.Children.Add(Wall());
        list.Children.Add(status);
        if (problem.Length > 0) list.Children.Add(new Note(problem, "InkRed") { Margin = new Thickness(32, 0, 32, 10) });
        if (report is null) { if (problem.Length == 0) list.Children.Add(new Note("Asking the server") { Margin = new Thickness(32, 0, 32, 10) }); return; }
        var ports = report.Ports ?? [];
        Part("Reachable from outside", ports.Where(p => p is { Open: true, Local: false }), port => port.Yours ? new TextBlock { Text = "Fleet comes in here", Style = Paint.Style("Reading"), Margin = new Thickness(0, 0, 11, 0), VerticalAlignment = VerticalAlignment.Center } : Act("Close", port, false));
        Part("Listening", ports.Where(p => p is { Open: null, Local: false }), _ => null);
        Part("Only for the server itself", ports.Where(p => p.Open == false || p.Local), port => port.Local || report.Firewall?.Enabled != true ? null : Act("Open", port, true));
        if (ports.Count == 0 && problem.Length == 0) list.Children.Add(new Note("Fleet sees nothing that listens on this server") { Margin = new Thickness(32, 12, 32, 0) });
        if (rules.Count == 0) return;
        var words = new TextBlock { Text = string.Join('\n', rules), Style = Paint.Style("Code"), TextWrapping = TextWrapping.Wrap, IsTextSelectionEnabled = true };
        list.Children.Add(new Expander { Header = "The rules as the firewall writes them", Content = words, Margin = new Thickness(32, 18, 32, 20), HorizontalAlignment = HorizontalAlignment.Stretch, HorizontalContentAlignment = HorizontalAlignment.Left });
    }

    /// <summary>Whether anything keeps strangers out, in a sentence.</summary>
    private Border Wall()
    {
        var wall = report?.Firewall;
        bool isOn = wall?.Enabled == true, isKnown = !string.IsNullOrEmpty(wall?.Kind);
        var title = report is null ? "" : isOn ? "The firewall is on" : isKnown ? "The firewall is off" : "No firewall that Fleet knows";
        var more = report is null ? "" : !string.IsNullOrEmpty(wall?.Error) ? wall.Error : isOn ? "It lets in only what is listed first" : isKnown ? "Everything that listens can be reached" : "";
        List<FrameworkElement> acts = [];
        if (isKnown && !isOn) acts.Add(Pane.Act("Switch it on", null, () => Change((client, yes) => client.SwitchFirewall(server, true, yes))));
        if (isOn) acts.Add(Pane.Act("Open a port", null, () => _ = main.Present(new PortDialog(server, wall!.Kind == "ufw", () => Read(again: true)))));
        MenuFlyout Others()
        {
            var menu = new MenuFlyout { Placement = Microsoft.UI.Xaml.Controls.Primitives.FlyoutPlacementMode.BottomEdgeAlignedRight };
            void Add(string text, Action action) { var item = new MenuFlyoutItem { Text = text }; item.Click += (_, _) => action(); menu.Items.Add(item); }
            Add("Look again", () => Read(again: true));
            if (isOn) Add("Switch the firewall off…", () => Off());
            return menu;
        }
        var more2 = Bars.Opens(new Button { Style = Paint.Style("QuietButton"), Padding = default, Width = 28, Height = 28, HorizontalContentAlignment = HorizontalAlignment.Center, Content = new FontIcon { Glyph = "\uE712", FontSize = 14 } }, Others);
        AutomationProperties.SetName(more2, "More for the firewall");
        acts.Add(more2);
        var head = Bars.Head(title, more, acts);
        if (report is null) return new Border { Child = head };
        var sign = new StatusSign { Health = isOn ? Health.Ok : isKnown ? Health.Attention : Health.Pending, Margin = new Thickness(20, 2, 0, 0) };
        head.Padding = new Thickness(9, 0, 12, 0);
        Grid.SetColumn(head, 1);
        return new Border { Child = new Grid { ColumnDefinitions = { new ColumnDefinition { Width = GridLength.Auto }, new ColumnDefinition() }, Children = { sign, head } } };
    }

    private async void Off()
    {
        if (await main.Confirm("Switch the firewall off?", "Everything that listens can be reached from outside then. It goes on again by itself, unless you keep it off.", "Switch it off")) Change((client, yes) => client.SwitchFirewall(server, false, yes));
    }

    private void Part(string title, IEnumerable<Feature.Port> some, Func<Feature.Port, FrameworkElement?> act)
    {
        List<Feature.Port> ports = [.. some.OrderBy(p => p.Number)];
        if (ports.Count == 0) return;
        list.Children.Add(new Border { BorderBrush = Paint.Brush("Line"), BorderThickness = new Thickness(0, 0, 0, 1), Child = Bars.Head(title, $"{ports.Count}") });
        foreach (var port in ports)
        {
            var name = port.What.Length > 0 ? port.What : Known.Port(port.Number) is var usual && usual.StartsWith("Port ", StringComparison.Ordinal) ? "" : usual;
            var who = !port.Listening ? "Open, but nothing answers here" : port.Open != true || string.IsNullOrEmpty(port.From) ? "" : port.From == "anywhere" ? "For everybody" : $"Only from {port.From}";
            var acts = new StackPanel { Orientation = Orientation.Horizontal, VerticalAlignment = VerticalAlignment.Center };
            if (main.Model.HasTunnels(server) && port is { Listening: true, Protocol: "tcp", Yours: false })
            {
                var tunnel = Pane.Act("Tunnel", null, () => main.Go("tunnel:" + server), "BareButton");
                ToolTipService.SetToolTip(tunnel, "Reach it from this PC without opening it to others");
                AutomationProperties.SetName(tunnel, $"Tunnel to port {port.Shown}");
                acts.Children.Add(tunnel);
            }
            if (act(port) is { } own) acts.Children.Add(own);
            var cells = new FrameworkElement[] { Cell.Text(port.Shown, "InkText", code: true), Cell.Text(name, "InkText"), Cell.Text(who), acts };
            var row = new Grid
            {
                Height = 50, Padding = new Thickness(32, 0, 16, 0), ColumnSpacing = 16, BorderBrush = Paint.Brush("Line"), BorderThickness = new Thickness(0, 0, 0, 1),
                ColumnDefinitions = { new ColumnDefinition { Width = new GridLength(96) }, new ColumnDefinition { Width = new GridLength(190) }, new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } },
            };
            foreach (var (column, cell) in cells.Index()) { Grid.SetColumn(cell, column); row.Children.Add(cell); }
            list.Children.Add(row);
        }
    }

    private Button Act(string title, Feature.Port port, bool open)
    {
        var button = Pane.Act(title, null, () => Change((client, yes) => client.SetPort(server, port.Number, port.Protocol, open, yes)), "BareButton");
        AutomationProperties.SetName(button, $"{title} port {port.Shown}");
        return button;
    }

    private async void Change(Func<FleetClient, bool, Task<bool>> work)
    {
        var changed = true;
        if (!await status.Send(this, async (client, yes) => { changed = await work(client, yes); await main.Model.Features.Refresh(["guards"]); }, Wording.Where([server], main.Model.Servers))) return;
        if (!changed) main.Model.Notice = new("It was like that already");
        Read(again: true);
    }
}

/// <summary>Opens a port to everybody, or to some addresses.</summary>
internal sealed partial class PortDialog : FormDialog
{
    private readonly string server;
    private readonly Action done;
    private string port = "", protocol = "tcp", from = "";
    private readonly Note known = new(above: 6, isQuiet: true);

    public PortDialog(string server, bool canAddRules, Action done) : base($"Open a port on {server}", "It closes again by itself after three minutes unless you keep it. So a mistake cannot lock you out", "Open")
    {
        (this.server, this.done) = (server, done);
        var number = Fields.Text("", text => { port = text.Trim(); known.Text = Number is { } n && Known.Port(n) is var name && !name.StartsWith("Port ", StringComparison.Ordinal) ? name : ""; Check(); }, "Port", "443", isCode: true);
        number.Width = 110;
        var line = new StackPanel { Orientation = Orientation.Horizontal, Spacing = 10, Children = { number, Fields.Switch([new() { Id = "tcp", Title = "TCP" }, new() { Id = "udp", Title = "UDP" }], protocol, id => { protocol = id; Check(); }, "Protocol") } };
        Form.Children.Add(Pane.Field("Port", new StackPanel { Children = { line, known } }, above: 16));
        if (canAddRules) Form.Children.Add(Pane.Field("For whom", Fields.Text("", text => { from = text.Trim(); Check(); }, "For whom", "Everybody, or a network such as 10.0.0.0/8"), above: 14));
        Opened += (_, _) => number.Focus(FocusState.Programmatic);
        Check();
    }

    private int? Number => int.TryParse(port, NumberStyles.None, CultureInfo.InvariantCulture, out var number) && number is > 0 and < 65536 ? number : null;
    protected override bool Ready => Number is not null;

    protected override async Task Do(FleetClient client, bool yes)
    {
        var changed = await (from.Length == 0 ? client.SetPort(server, Number!.Value, protocol, true, yes) : client.AddFirewallRule(server, $"allow from {from} to any port {Number}/{protocol}", yes));
        if (!changed) Main.Model.Notice = new("It was open already");
        await Main.Model.Features.Refresh(["guards"]);
    }

    protected override bool Done() { done(); return true; }
}
