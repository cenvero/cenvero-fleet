// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

using Fleet.App.Controls;
using Microsoft.UI.Xaml.Input;

namespace Fleet.App.Views;

/// <summary>What the servers have in common, and which one is different.</summary>
public sealed partial class ComparePage : UserControl, IPlace, IDrawn
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly Sheet sheet = new() { Called = "Answers" };
    private readonly ContentControl above = new() { HorizontalContentAlignment = HorizontalAlignment.Stretch, IsTabStop = false };
    private readonly FreePane pane;
    private readonly ServerPicker picker = new();
    private readonly TextBox program = new() { PlaceholderText = "nginx", IsSpellCheckEnabled = false };
    private readonly Button go;
    private readonly StackPanel form;
    private readonly ContentControl choice = new() { HorizontalContentAlignment = HorizontalAlignment.Stretch, IsTabStop = false };
    private string what = "", shown = "";
    private bool began;

    public ComparePage()
    {
        pane = new(ShowDetails);
        AutomationProperties.SetName(program, "Program");
        program.TextChanged += (_, _) => Enable();
        program.KeyDown += (_, args) => { if (args.Key == Windows.System.VirtualKey.Enter && go!.IsEnabled) { args.Handled = true; Compare(); } };
        picker.Chosen += _ => Enable();
        go = Pane.Act("Compare", null, Compare, "AccentButton");
        form = new StackPanel { Margin = new Thickness(0, 0, 0, 20), Children = { Pane.Title("Compare"), Pane.Field("What", new StackPanel { Spacing = 8, Children = { choice, program } }, above: 12), Pane.Field("Where", picker, above: 14), new Border { Margin = new Thickness(0, 16, 0, 0), Child = go } } };
        sheet.Columns = new(new("answer", "Answer", 200, 1, sorts: false), new("servers", "Servers", 200, 0.8, sorts: false), new("count", "Count", 50, right: true, sorts: false));
        sheet.Above = above;
        sheet.Empty = Bars.Beginning("What runs where?", "Compare the system, the kernel or any program across your servers, and see which one is different");
        sheet.Picks += pane.Show;
        Content = sheet;
    }

    public FrameworkElement Details => pane;
    public bool Needs => true;
    public bool Land() => picker.Land();

    private List<OfferChoice> Choices => main.Model.Jobs.Offer("compare")?.Params.Find(p => p.Id == "what")?.Choices ?? [];

    public void Come(object? asked, bool isNew)
    {
        main.Model.Jobs.PropertyChanged += Changed;
        if (!began && Choices.Count > 0) Begin();
        // Those that were picked in a list are what one wants to compare.
        if (asked is IReadOnlyList<string> { Count: > 0 } servers) picker.Now = servers;
        Show();
    }

    public void Leave() => main.Model.Jobs.PropertyChanged -= Changed;
    public void Redraw() { shown = ""; Show(); }

    private void Changed(object? sender, System.ComponentModel.PropertyChangedEventArgs args)
    {
        if (!began && Choices.Count > 0) Begin();
        Show();
    }

    /// <summary>Begins with what was compared last.</summary>
    private void Begin()
    {
        began = true;
        var last = main.Model.Jobs.Last("compare");
        what = last?.Params.GetValueOrDefault("what") ?? Choices[0].Id;
        choice.Content = Fields.Choice(Choices, what, id => { what = id; Enable(); }, "What");
        program.Text = last?.Params.GetValueOrDefault("name") ?? "";
        List<string> before = last is null ? [] : [.. main.Model.Servers.Select(s => s.Name).Where(n => last.On(n) is not null)];
        picker.Now = before.Count > 0 ? before : [.. main.Model.Servers.Select(s => s.Name)];
    }

    private void Enable()
    {
        program.Visibility = what == "package" ? Visibility.Visible : Visibility.Collapsed;
        go.IsEnabled = picker.Now.Count > 0 && (what != "package" || program.Text.Trim().Length > 0) && main.Model.Jobs.Last("compare") is not { IsOver: false };
    }

    private void Show()
    {
        Enable();
        if (main.Model.Jobs.Last("compare") is not { } run)
        {
            above.Content = null;
            sheet.Show([]);
            pane.Show();
            return;
        }
        var answers = Jobs.Compared(run.Results);
        var asked = run.Params.GetValueOrDefault("what") == "package" ? run.Params.GetValueOrDefault("name", "") : Choices.Find(c => c.Id == run.Params.GetValueOrDefault("what"))?.Title ?? "";
        var (title, more) = (run.IsOver ? Jobs.Difference(answers) : "Comparing", $"{asked} on {(run.Total == 1 ? "one server" : $"{run.Total} servers")}, {Wording.Ago(run.StartedAt, main.Model.Now)}");
        if (title + more != shown) (shown, above.Content) = (title + more, Bars.Head(title, more));
        List<string> waiting = [.. run.Results.Where(r => !r.IsOver).Select(r => r.Server)];
        sheet.Show(
        [
            .. answers.Select(a => Row(a.Text, a.Servers, new StatusSign { Health = answers.Count > 1 && answers[0].Servers.Count > 1 && a != answers[0] ? Health.Attention : Health.Ok }, code: true)),
            // Why a server has nothing to compare is its own sentence: no answer, a rule, an approval.
            .. run.Results.Where(r => r.IsOver && r.State != JobState.Done).GroupBy(r => r.Words).Select(g => Row(g.Key, [.. g.Select(r => r.Server)], new StatusSign { Health = g.Any(r => r.IsBad) ? Health.Offline : Health.Pending })),
            .. waiting.Count > 0 ? new[] { Row("Asking", waiting, new StatusSign { State = JobState.Running }) } : [],
        ]);
        pane.Show();
    }

    private static SheetRow Row(string text, IReadOnlyList<string> servers, StatusSign sign, bool code = false)
    {
        var names = string.Join(", ", servers);
        return new(text, $"{names} {sign.Health} {sign.State}", $"{text}: {names}", () => [Cell.Named(new StatusSign { State = sign.State, Health = sign.Health }, text, code: code), Cell.Text(names), Cell.Text($"{servers.Count}", "InkText", right: true)]);
    }

    private void ShowDetails()
    {
        var picked = sheet.Picked;
        var run = main.Model.Jobs.Last("compare");
        List<string> servers = picked is null || run is null ? [] : [.. run.Results.Where(r => r.Value?.Text == picked || r.State != JobState.Done && r.Words == picked).Select(r => r.Server)];
        pane.Say("compare", $"{picked} {string.Join(',', servers)}", () =>
        [
            form,
            picked is null ? null : Pane.Part("On these servers", servers.Take(20).Select(name => Pane.Line(name, "", main.Model.Server(name)?.Group ?? "", go: () => main.Open(name)))),
        ]);
    }

    private void Compare()
    {
        List<string> servers = [.. picker.Now];
        if (what == "package") main.Model.Jobs.Ask("compare", servers, ("what", what), ("name", program.Text.Trim()));
        else main.Model.Jobs.Ask("compare", servers, ("what", what));
    }
}
