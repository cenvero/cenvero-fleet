// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Controls;

namespace Fleet.App.Views;

/// <summary>Who may do what with Fleet, and what has been done.</summary>
public sealed partial class SecurityPage : TabsPage
{
    private static AppModel Model => MainWindow.Current.Model;

    public SecurityPage() : base("Security",
    [
        new("access", "Access", () => Model.Has("tokens"), () => Model.Features.Tokens.Count, () => new AccessView()),
        new("secrets", "Secrets", () => Model.Has("secrets"), () => Model.Features.Secrets.Count, () => new SecretsView()),
        new("rules", "Rules", () => Model.Has("rules"), () => Model.Features.Rules.Count, () => new RulesView()),
        new("keys", "Keys", () => Model.Has("keys"), () => 0, () => new KeysView()),
        new("log", "Audit log", () => Model.Has("log"), () => 0, () => new LogView()),
    ]) { }
}

/// <summary>Everybody and everything that has a way in, and how far it goes.</summary>
public sealed partial class AccessView : FeaturePart
{
    private readonly Dictionary<string, IReadOnlyList<Feature.LogEntry>> used = [];
    private string asked = "";

    public AccessView() : base("Access", new(
        new("name", "Name", 130, 0.4, sorts: false), new("for", "For", 80, leaves: 3, sorts: false), new("may", "May", 150, 1, sorts: false),
        new("servers", "Servers", 110, 0.5, leaves: 2, sorts: false), new("expires", "Expires", 80, right: true, sorts: false), new("used", "Last used", 100, right: true, leaves: 1, sorts: false)), "tokens") =>
        Sheet.Empty = Bars.Beginning("No access granted", "Give access to selected servers and commands");

    public override string? New => "New access";
    protected override string? First => Features.Tokens.FirstOrDefault()?.Prefix;
    public override void Make() => _ = Main.Present(new NewAccessDialog());

    protected override void Show() => Sheet.Show([.. Features.Tokens.Select(token =>
    {
        var (rights, expiry, last) = (token.Rights, token.Expiry(Model.Now), token.Use?.Last is { } at ? Wording.Ago(at, Model.Now) : "never");
        return new SheetRow(token.Prefix, $"{token.Name} {rights.Short} {token.Where} {expiry} {last}", $"{token.Name}, {token.Who}. May: {string.Join(", ", rights.May)}. On {token.Where}. Ends {expiry}, last used {last}", () =>
        [
            Cell.Text(token.Name, "InkText", strong: true), Cell.Text(token.Who), Cell.Text(rights.Short, "InkText"), Cell.Text(token.Where),
            Cell.Text(expiry, token.IsOver(Model.Now) || token.Expires is null ? "InkAmber" : "InkText", right: true), Cell.Text(last, "InkText3", right: true),
        ]);
    })]);

    /// <summary>What was done with it lately, read when it is looked at.</summary>
    private async void Look(Feature.Token token)
    {
        var now = $"{token.Prefix} {token.Use?.Last}";
        if (now == asked) return;
        asked = now;
        if (Model.IsDemo) { used[token.Prefix] = [.. DemoFeatures.Activity.Where(e => e.Who == token.Name)]; return; }
        if (Model.Client is not { } client) return;
        try { used[token.Prefix] = await client.TokenActivity(token.Prefix); ShowDetails(); }
        catch (FleetError) { asked = ""; }
    }

    protected override (string, string, Func<IEnumerable<UIElement?>>) About(string? picked)
    {
        if (Features.Tokens.FirstOrDefault(t => t.Prefix == picked) is not { } token) return ("", "none", () => []);
        Look(token);
        var (rights, entries, secrets) = (token.Rights, used.GetValueOrDefault(token.Prefix) ?? [], token.AllowSecrets ?? []);
        var mayNot = rights.MayNot.Concat(token.Scoped != false && secrets.Count == 0 ? ["Use stored secrets"] : Array.Empty<string>()).ToList();
        return (token.Prefix, $"{token.Prefix} {token.Name} {token.Use?.Count} {string.Join(',', entries.Take(5).Select(e => e.Id))} {token.Expiry(Model.Now)}", () =>
        [
            new StackPanel { Margin = new Thickness(0, 0, 0, 16), Children = { Pane.Title(token.Name), Pane.Words($"{token.Who}, made {Wording.Day(token.Created)}") } },
            Pane.Part("May", [.. rights.May.Count == 0 ? [Pane.Words("Nothing")] : rights.May.Select(m => (UIElement?)Pane.Line(m)), .. secrets.Select(s => Pane.Line("Use the secret", s))]),
            mayNot.Count == 0 ? null : Pane.Part("May not", mayNot.Select(m => Pane.Line(m, ink: "InkText2"))),
            Pane.Part("Where", Pane.Words(token.Where, "InkText")),
            token.Use is not { } use ? null : Pane.Part(use.Count == 1 ? "Used once" : $"Used {use.Count} times",
            [
                .. entries.Take(5).Select(e => Pane.Event(e.Action, e.Server ?? "", Wording.Moment(e.At, Model.Now), null, () => Main.Go("log"))),
                entries.Count == 0 && use.Last is { } last ? Pane.Line("Last used", "", Wording.Ago(last, Model.Now)) : null,
            ]),
            Foot(token),
        ]);
    }

    private Grid Foot(Feature.Token token)
    {
        var prefix = new TextBlock { Text = token.Prefix, Style = Paint.Style("Code"), Foreground = Paint.Brush("InkText3"), VerticalAlignment = VerticalAlignment.Center, IsTextSelectionEnabled = true, Margin = new Thickness(0, 12, 0, 0) };
        ToolTipService.SetToolTip(prefix, "The first characters of the token, to recognise it");
        Grid.SetColumn(prefix, 1);
        return new Grid { ColumnDefinitions = { new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } }, Children = { Pane.Acts(Pane.Act("Revoke", null, () => Revoke(token), "GraveButton")), prefix } };
    }

    private async void Revoke(Feature.Token token)
    {
        if (!await Main.Confirm($"Revoke access for {token.Name}?", "This token stops working at once.", "Revoke")) return;
        Model.Attempt(async () => { if (Model.Client is not { } client) return; await client.RevokeToken(token.Prefix); await Features.Refresh(["tokens"]); });
    }
}

/// <summary>Gives somebody or something a way in, with no more than it needs.</summary>
internal sealed partial class NewAccessDialog : FormDialog
{
    private readonly HashSet<string> rights = [], secrets = [], groups = [];
    private IReadOnlyList<string> servers = [];
    private IReadOnlyList<Feature.TagGroup> known = [];
    private string name = "", kind = "person", extent = "look", place = "servers", value = "";
    private int days = 30;
    private readonly TextBox called;
    private readonly StackPanel may = new(), where = new();
    private readonly Note all = new("Also change and remove things. This is as much as you may", "InkAmber", above: 6, isQuiet: true), ever = new("", "InkAmber", above: 6, isQuiet: true), full = new("With this one can do anything on these servers in the end", "InkAmber", above: 6, isQuiet: true), missing = new(ink: "InkText3", above: 12, isQuiet: true);
    private readonly StackPanel secretTicks = new();
    private readonly ServerPicker picker = new();
    private readonly ContentControl places = new() { IsTabStop = false };

    public NewAccessDialog() : base("New access", "Somebody else, a script or an AI agent can use Fleet with it, but only as far as you say here", "Create access")
    {
        called = Fields.Text("", text => { name = text.Trim(); Check(); Missing(); }, "Name", "Mira");
        var whom = Fields.Switch([Choice("person", "Person"), Choice("script", "Script"), Choice("agent", "AI agent")], kind, id => { kind = id; called.PlaceholderText = id switch { "person" => "Mira", "script" => "Nightly checks", _ => "Build assistant" }; }, "For whom");
        Grid.SetColumn(called, 1);
        Form.Children.Add(Pane.Field("For whom", new Grid { ColumnSpacing = 10, ColumnDefinitions = { new ColumnDefinition { Width = GridLength.Auto }, new ColumnDefinition() }, Children = { whom, called } }, above: 16));

        foreach (var right in Right.All) may.Children.Add(Inputs.Tick(right.Title, false, on => { if (on) rights.Add(right.Id); else rights.Remove(right.Id); Changed(); }));
        may.Children.Add(full);
        if (Main.Model.Features.Secrets.Count > 0)
        {
            secretTicks.Children.Add(new TextBlock { Text = "Secrets it may use", Style = Paint.Style("Label"), Margin = new Thickness(0, 8, 0, 2) });
            foreach (var secret in Main.Model.Features.Secrets) secretTicks.Children.Add(Inputs.Tick(secret.Name, false, on => { if (on) secrets.Add(secret.Name); else secrets.Remove(secret.Name); }));
        }
        may.Children.Add(secretTicks);
        Form.Children.Add(Pane.Field("May", new StackPanel { Children = { Fields.Switch([Choice("look", "Look at everything"), Choice("chosen", "Only what I tick"), Choice("all", "Everything")], extent, id => { extent = id; Changed(); }, "May"), may, all } }, above: 16));

        picker.Chosen += chosen => { servers = chosen; Changed(); };
        picker.Margin = new Thickness(0, 8, 0, 0);
        Form.Children.Add(Pane.Field("Where", new StackPanel { Children = { places, picker, where } }, above: 16));
        Form.Children.Add(Pane.Field("Ends", new StackPanel { Children = { Fields.List([Choice("7", "After 7 days"), Choice("30", "After 30 days"), Choice("90", "After 90 days"), Choice("365", "After a year"), Choice("0", "Never")], "30", id => { days = int.Parse(id, System.Globalization.CultureInfo.InvariantCulture); Changed(); }, "Ends"), ever } }, above: 16));
        Form.Children.Add(missing);
        ShowPlaces();
        Changed();
        Opened += (_, _) => called.Focus(FocusState.Programmatic);
        // The value is nowhere else, so it is not kept longer than it is shown.
        Closed += (_, _) => value = "";
        ReadGroups();
    }

    private static OfferChoice Choice(string id, string title) => new() { Id = id, Title = title };

    private async void ReadGroups()
    {
        if (Main.Model.IsDemo) known = DemoFeatures.Groups;
        else if (Main.Model.Client is { } client && Main.Model.Has("tags")) try { known = await client.TagGroups(); } catch (FleetError) { return; }
        ShowPlaces();
    }

    private void ShowPlaces()
    {
        List<OfferChoice> choices = [Choice("servers", "Servers"), Choice("all", "All servers")];
        if (known.Count > 0) choices.Insert(1, Choice("groups", "Groups"));
        places.Content = Fields.Switch(choices, place, id => { place = id; Changed(); }, "Where");
        where.Children.Clear();
        foreach (var group in known)
        {
            var count = group.Servers?.Count ?? 0;
            where.Children.Add(Inputs.Tick(group.Name, groups.Contains(group.Expr), on => { if (on) groups.Add(group.Expr); else groups.Remove(group.Expr); Changed(); }, $"{(count == 1 ? "1 server" : $"{count} servers")}, and those that join later"));
        }
    }

    private List<Right> Chosen => [.. Right.All.Where(r => extent == "chosen" && rights.Contains(r.Id))];

    private string? What => name.Length == 0 ? "Give it a name" : extent == "chosen" && rights.Count == 0 ? "Tick at least one thing" : place == "servers" && servers.Count == 0 ? "Choose the servers" : place == "groups" && groups.Count == 0 ? "Tick at least one group" : null;
    protected override bool Ready => What is null;
    private void Missing() => missing.Text = name.Length > 0 ? What ?? "" : "";

    private void Changed()
    {
        static Visibility See(bool yes) => yes ? Visibility.Visible : Visibility.Collapsed;
        var power = Chosen.Any(r => r.IsFullControl);
        (may.Visibility, all.Visibility, full.Visibility, secretTicks.Visibility) = (See(extent == "chosen"), See(extent == "all"), See(power), See(power));
        (picker.Visibility, where.Visibility) = (See(place == "servers"), See(place == "groups"));
        ever.Text = days == 0 ? "Whoever finds the token one day can still use it" : "";
        Check();
        Missing();
    }

    protected override async Task Do(FleetClient client, bool yes)
    {
        var chosen = Chosen;
        value = await client.CreateToken(new(name, kind, place == "servers" ? servers : [], place == "groups" ? [.. groups.Order(StringComparer.Ordinal)] : [],
            [.. chosen.SelectMany(r => r.Commands)], chosen.Any(r => r.IsFullControl) ? [.. secrets.Order(StringComparer.Ordinal)] : [],
            // What changes something is refused without this, even when it is on the list.
            ReadOnlyDefault: extent != "all", DestructiveAllowed: extent == "all" || chosen.Any(r => r.Changes),
            Expires: days == 0 ? null : DateTimeOffset.UtcNow.AddDays(days)));
        await Main.Model.Features.Refresh(["tokens"]);
    }

    protected override bool Done()
    {
        Present(value);
        return false;
    }

    /// <summary>The token, once and never again.</summary>
    internal void Present(string token)
    {
        var words = new TextBlock { Text = token, Style = Paint.Style("Code"), FontSize = 14, TextWrapping = TextWrapping.Wrap, IsTextSelectionEnabled = true, VerticalAlignment = VerticalAlignment.Center };
        AutomationProperties.SetName(words, "The token");
        var copy = Inputs.Copy(token, "Copy", "AccentButton", isSecret: true);
        AutomationProperties.SetName(copy, "Copy the token");
        Grid.SetColumn(copy, 1);
        Show(new StackPanel
        {
            Children =
            {
                Inputs.About("Copy the token now. Fleet shows it only this once"),
                new Border { Style = Paint.Style("FieldBox"), Margin = new Thickness(0, 14, 0, 14), Child = new Grid { ColumnSpacing = 12, ColumnDefinitions = { new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } }, Children = { words, copy } } },
                Inputs.About("Where it is used, it belongs into the variable FLEET_TOKEN"),
            },
        }, $"Access for {name}");
    }

    /// <summary>For the pictures.</summary>
    internal void Pretend(string who)
    {
        called.Text = name = who;
        Present("flt_3v0-an-example-that-opens-nothing-7q2m9x");
    }
}
