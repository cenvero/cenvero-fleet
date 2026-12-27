// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using System.ComponentModel;
using Fleet.App.Controls;
using Windows.System;

namespace Fleet.App.Views;

/// <summary>Stored passwords and the like: only their names, never what they are.</summary>
public sealed partial class SecretsView : FeaturePart
{
    public SecretsView() : base("Secrets", new(new("name", "Name", 190, 0.4, sorts: false), new("used", "Used by", 180, 1, sorts: false)), "secrets") =>
        Sheet.Empty = Bars.Beginning("No secrets", "Store a value so that playbooks can use it by name");

    public override string? New => "New secret";
    protected override string Purpose => "Passwords and keys for playbooks and commands, used by name. Nobody can read a value back";
    public override void Make() => Fill(new SecretForm(null, name => Close(name)));

    protected override void Show() => Sheet.Show([.. Features.Secrets.Select(secret =>
    {
        var (used, ago) = (string.Join(", ", (secret.UsedBy ?? []).Select(u => u.Name)), Wording.Ago(secret.Created, Model.Now));
        return new SheetRow(secret.Name, $"{used} {ago}", $"{secret.Name}, {(used.Length > 0 ? $"used by {used}" : "not used")}, created {ago}", () => [Cell.Text(secret.Name, "InkText", code: true), Cell.Text(used.Length > 0 ? used : "–")]);
    })]);

    protected override (string, string, Func<IEnumerable<UIElement?>>) About(string? picked)
    {
        if (Features.Secrets.FirstOrDefault(s => s.Name == picked) is not { } secret) return ("", "none", () => []);
        var used = secret.UsedBy ?? [];
        return (secret.Name, $"{secret.Name} {secret.Created} {string.Join(',', used)}", () =>
        [
            new StackPanel { Margin = new Thickness(0, 0, 0, 16), Children = { Pane.Title(secret.Name), Pane.Words($"Stored {Wording.Ago(secret.Created, Model.Now)}. Fleet never shows the value") } },
            used.Count == 0 ? null : Pane.Part("Used by", used.Select(u => Pane.Line(u.Name, "", u.Kind))),
            Pane.Acts(Pane.Act("Replace", null, () => Fill(new SecretForm(secret.Name, name => Close(name)))), Pane.Act("Remove", null, () => Remove(secret), "GraveButton")),
        ]);
    }

    private async void Remove(Feature.Secret secret)
    {
        if (!await Main.Confirm($"Remove {secret.Name}?", "Anything that uses this secret may stop working.", "Remove")) return;
        Model.Attempt(async () => { if (Model.Client is not { } client) return; await client.RemoveSecret(secret.Name); await Features.Refresh(["secrets"]); });
    }
}

/// <summary>A new secret, or another value for one that is there.</summary>
internal sealed partial class SecretForm : UserControl
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly Action<string?> done;
    private readonly string? known;
    private readonly PasswordBox value = new() { PlaceholderText = "New value" };
    private readonly NumberBox length;
    private readonly Note taken = new("That name is in use. Choose Replace to change the value", "InkAmber", above: 5);
    private readonly Sending status = new();
    private readonly Button save;
    private string name = "";
    private bool isRandom;
    private int characters = 32;

    public SecretForm(string? known, Action<string?> done)
    {
        (this.known, this.done) = (known, done);
        AutomationProperties.SetName(value, "New value");
        value.PasswordChanged += (_, _) => Check();
        length = Fields.Number(characters, now => { characters = now ?? 32; Check(); }, "Characters", 16, 128);
        save = Pane.Act(known is null ? "Save secret" : "Replace secret", null, Save, main.PrimaryStyle);
        Content = new StackPanel
        {
            Children =
            {
                Pane.Title(known is null ? "New secret" : $"Replace {known}"),
                Inputs.About("Fleet does not show the value once it is saved"),
                new StackPanel { Visibility = known is null ? Visibility.Visible : Visibility.Collapsed, Children = { Pane.Field("Name", Fields.Text("", text => { name = text.Trim(); Check(); }, "Name", "deploy-token", isCode: true), above: 14), taken } },
                Pane.Field("Value", new StackPanel { Spacing = 8, Children = { Fields.Switch([new() { Id = "own", Title = "Enter it" }, new() { Id = "random", Title = "Have one made" }], "own", id => { isRandom = id == "random"; Check(); }, "Value"), value, length } }, above: 14),
                Pane.Acts(save, Pane.Act("Cancel", null, () => done(known), "BareButton")), status,
            },
        };
        // The value stays nowhere longer than it is needed.
        Unloaded += (_, _) => value.Password = "";
        Check();
    }

    private void Check()
    {
        status.Forget();
        var isTaken = known is null && main.Model.Features.Secrets.Any(s => s.Name == name);
        (value.Visibility, length.Visibility) = isRandom ? (Visibility.Collapsed, Visibility.Visible) : (Visibility.Visible, Visibility.Collapsed);
        taken.Visibility = isTaken ? Visibility.Visible : Visibility.Collapsed;
        save.IsEnabled = !isTaken && (known is not null || name.Length > 0) && (isRandom || value.Password.Length > 0);
    }

    private async void Save()
    {
        var called = known ?? name;
        var typed = value.Password;
        if (!await status.Send(this, async (client, _) =>
        {
            await (!isRandom ? client.SetSecret(called, typed, isNew: known is null) : known is null ? client.MakeSecret(called, characters) : client.RotateSecret(called, characters));
            await main.Model.Features.Refresh(["secrets"]);
        })) return;
        value.Password = "";
        main.Model.Notice = new(known is null ? "The secret is stored" : "It has a new value");
        done(called);
    }
}

/// <summary>What never runs, what asks first and what is hidden.</summary>
public sealed partial class RulesView : UserControl, IPart, IDrawn
{
    private static readonly (string Id, string Title, string About, string Example)[] Parts =
    [
        ("never", "Never run", "A command that contains one of these is refused", "rm -rf /"),
        ("ask", "Ask first", "A command that contains one of these waits for a yes", "reboot"),
        ("hide", "Hide in output", "What fits one of these patterns is replaced by stars", @"pin=\d+"),
    ];

    private readonly MainWindow main = MainWindow.Current;
    private readonly StackPanel list = new();
    private readonly StackPanel details;
    private bool isTrying;
    private readonly Note verdict = new(above: 10);
    private readonly StatusSign sign = new() { VerticalAlignment = VerticalAlignment.Top, Margin = new Thickness(0, 14, 0, 0) };
    private readonly TextBox line;
    private readonly Button attempt;
    private string adding = "", typed = "", shown = "";
    private bool isBusy;

    public RulesView()
    {
        Content = new ScrollViewer { Style = Paint.Style("PageScroller"), Content = list };
        line = Fields.Text("", _ => { Say("", JobState.Pending); attempt!.IsEnabled = line!.Text.Trim().Length > 0; }, "A command", "sudo reboot", isCode: true);
        line.PreviewKeyDown += (_, args) => { if (args.Key == VirtualKey.Enter) { args.Handled = true; Try(); } };
        attempt = Pane.Act("Try", null, Try);
        attempt.IsEnabled = false;
        Grid.SetColumn(attempt, 1);
        Grid.SetColumn(verdict, 1);
        details = new StackPanel
        {
            Children =
            {
                Pane.Title("Try a command"),
                new StackPanel
                {
                    Children =
                    {
                        Inputs.About("It does not run"),
                        new Grid { Margin = new Thickness(0, 7, 0, 0), ColumnSpacing = 6, ColumnDefinitions = { new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } }, Children = { line, attempt } },
                        new Grid { ColumnSpacing = 9, ColumnDefinitions = { new ColumnDefinition { Width = GridLength.Auto }, new ColumnDefinition() }, Children = { sign, verdict } },
                    },
                },
            },
        };
        Say("", JobState.Pending);
    }

    public FrameworkElement Details => details;
    public bool HasDetails => isTrying;
    public bool IsMaking => isTrying;
    public void LetGo() => Try(false);

    /// <summary>Opens the place to try a command beside the rules, or closes it.</summary>
    internal void Try(bool now)
    {
        isTrying = now;
        Show();
        main.FitDetails();
        if (now) line.Focus(FocusState.Programmatic);
    }

    private Feature.Rules Now => main.Model.Features.Rules;

    public void Come(object? what, bool isNew) { main.Model.Features.PropertyChanged += Changed; Show(); }
    public void Leave() => main.Model.Features.PropertyChanged -= Changed;
    public void Redraw() { shown = ""; Show(); }
    private void Changed(object? sender, PropertyChangedEventArgs args) { if (args.PropertyName == "rules") Show(); }

    private void Show()
    {
        var now = $"{isTrying} {adding} {isBusy} {Now.HideUsual} {string.Join('\n', Parts.Select(p => string.Join('\t', Now.Of(p.Id))))}";
        if (now == shown) return;
        shown = now;
        list.Children.Clear();
        var words = Pane.Words("Fleet holds every command against these, whoever wants it to run: you, a playbook, a script or an AI agent. While there is one for what never runs or asks first, no shell can be opened");
        (words.MaxWidth, words.HorizontalAlignment) = (560, HorizontalAlignment.Left);
        var attempts = Pane.Act("Try a command", null, () => Try(true));
        (attempts.VerticalAlignment, attempts.Visibility) = (VerticalAlignment.Top, isTrying ? Visibility.Collapsed : Visibility.Visible);
        Grid.SetColumn(attempts, 1);
        list.Children.Add(new Border { BorderBrush = Paint.Brush("Line"), BorderThickness = new Thickness(0, 0, 0, 1), Child = new Grid { Padding = new Thickness(20, 16, 12, 18), ColumnSpacing = 16, ColumnDefinitions = { new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } }, Children = { words, attempts } } });
        foreach (var (id, title, about, example) in Parts)
        {
            var add = Pane.Act("Add", null, () => { (adding, typed) = (id, ""); Show(); });
            (add.IsEnabled, add.Visibility) = (!isBusy, adding == id ? Visibility.Collapsed : Visibility.Visible);
            AutomationProperties.SetName(add, $"Add to “{title}”");
            list.Children.Add(new Border { BorderBrush = Paint.Brush("Line"), BorderThickness = new Thickness(0, 0, 0, 1), Child = Bars.Head(title, about, add) });
            var items = Now.Of(id);
            if (adding == id) list.Children.Add(Adding(id, title, example));
            else if (items.Count == 0) list.Children.Add(Row(Cell.Text("No rules", "InkText3")));
            foreach (var item in items)
            {
                var remove = Pane.Act("Remove", null, () => Change(id, [.. Now.Of(id).Where(r => r != item)]), "BareButton");
                remove.IsEnabled = !isBusy;
                AutomationProperties.SetName(remove, $"Remove {item}");
                list.Children.Add(Row(Cell.Text(item, "InkText", code: true), remove));
            }
        }
        var usual = new ToggleSwitch { IsOn = Now.HideUsual, OnContent = "", OffContent = "", MinWidth = 0, IsEnabled = !isBusy, VerticalAlignment = VerticalAlignment.Center };
        AutomationProperties.SetName(usual, "Hide usual secrets");
        usual.Toggled += (_, _) => { if (usual.IsOn != Now.HideUsual) Save(Now with { HideUsual = usual.IsOn }); };
        list.Children.Add(Row(new StackPanel { VerticalAlignment = VerticalAlignment.Center, Children = { new TextBlock { Text = "Usual secrets", Style = Paint.Style("Plain") }, new TextBlock { Text = "Passwords, tokens and keys, as Fleet knows them", Style = Paint.Style("Reading") } } }, usual, 56));
    }

    private static Border Row(FrameworkElement what, FrameworkElement? act = null, double height = 38)
    {
        var line = new Grid { Padding = new Thickness(20, 0, act is ToggleSwitch ? 12 : 4, 0), ColumnSpacing = 12, ColumnDefinitions = { new ColumnDefinition(), new ColumnDefinition { Width = GridLength.Auto } }, Children = { what } };
        if (act is not null)
        {
            act.VerticalAlignment = VerticalAlignment.Center;
            Grid.SetColumn(act, 1);
            line.Children.Add(act);
        }
        return new Border { Height = height, BorderBrush = Paint.Brush("Line"), BorderThickness = new Thickness(0, 0, 0, 1), Child = line };
    }

    private Border Adding(string id, string title, string example)
    {
        Button add = null!;
        void Add() { if (typed.Trim() is { Length: > 0 } rule) Change(id, Now.Of(id).Contains(rule) ? Now.Of(id) : [.. Now.Of(id), rule]); }
        var box = Fields.Text(typed, text => { typed = text; add.IsEnabled = text.Trim().Length > 0; }, title, example, isCode: true);
        add = Pane.Act("Add it", null, Add, "AccentButton");
        add.IsEnabled = typed.Trim().Length > 0;
        box.VerticalAlignment = VerticalAlignment.Center;
        box.PreviewKeyDown += (_, args) =>
        {
            if (args.Key == VirtualKey.Enter) Add(); else if (args.Key == VirtualKey.Escape) Stop(); else return;
            args.Handled = true;
        };
        box.Loaded += (_, _) => box.Focus(FocusState.Programmatic);
        void Stop() { adding = ""; Show(); }
        var row = Row(box, new StackPanel { Orientation = Orientation.Horizontal, Spacing = 6, Children = { add, Pane.Act("Cancel", null, Stop, "BareButton") } }, 48);
        row.IsHitTestVisible = !isBusy;
        return row;
    }

    private void Change(string id, List<string> items) => Save(Now.With(id, items));

    /// <summary>All or nothing, and only when nobody else has changed them meanwhile.</summary>
    private void Save(Feature.Rules rules)
    {
        if (isBusy) return;
        var before = Now;
        isBusy = true;
        Show();
        main.Model.Attempt(async () =>
        {
            try
            {
                if (main.Model.Client is not { } client) throw new FleetError(0, "offline", "Connect to Fleet to change rules");
                await client.SaveRules(rules, before);
                adding = "";
            }
            finally
            {
                await main.Model.Features.Refresh(["rules"]);
                isBusy = false;
                Show();
            }
        });
    }

    private void Say(string words, JobState state)
    {
        (verdict.Text, sign.State) = (words, state);
        sign.Visibility = words.Length > 0 ? Visibility.Visible : Visibility.Collapsed;
    }

    /// <summary>Says what would happen to a command, without running it.</summary>
    private async void Try()
    {
        if (line.Text.Trim() is not { Length: > 0 } command || main.Model.Client is not { } client) return;
        try
        {
            var answer = await client.TryCommand(command);
            var why = string.IsNullOrEmpty(answer.Rule) ? "" : $", because of “{answer.Rule}”";
            if (line.Text.Trim() != command) return;
            switch (answer.Result)
            {
                case "never": Say($"It would be refused{why}", JobState.Failed); break;
                case "ask": Say($"It would wait for a yes{why}", JobState.Approval); break;
                default: Say("It would run", JobState.Done); break;
            }
        }
        catch (FleetError problem) { Say(problem.Message, JobState.Failed); }
    }
}
