// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.App.Views;

/// <summary>Asks for what a job needs, and for a yes when it has consequences.</summary>
public sealed partial class JobDialog : ContentDialog, Controls.IDrawn
{
    private readonly MainWindow main = MainWindow.Current;
    private readonly JobQuestion question;
    private readonly Dictionary<string, string> values;

    public JobDialog(JobQuestion question)
    {
        this.question = question;
        values = new(question.Params);
        InitializeComponent();
        var place = question.Servers.Count == 1 ? question.Servers[0] : $"{question.Servers.Count} servers";
        var action = question.Params.GetValueOrDefault("action", "restart");
        action = char.ToUpperInvariant(action[0]) + action[1..];
        // The button names what it does, so that nobody has to read the question twice.
        (Title, PrimaryButtonText) = question.Offer.Id switch
        {
            "restart" => ($"Restart {place}?", $"Restart {place}"),
            "install-updates" => ($"Install updates on {place}?", "Install updates"),
            "service" when question.Params.TryGetValue("unit", out var unit) => ($"{action} {Known.Unit(unit)} on {place}?", $"{action} {Known.Unit(unit)}"),
            "service" => ($"{action} a service on {place}", action),
            "open-port" => ($"Open a port on {place}", "Open the port"),
            "close-port" => ($"Close port {question.Params.GetValueOrDefault("port")} on {place}?", "Close the port"),
            _ => ($"{question.Offer.Title} on {place}", question.Offer.Title),
        };
        About.Text = question.Rule ?? question.Offer.Confirm ?? question.Offer.About ?? "";
        About.Visibility = About.Text.Length > 0 ? Visibility.Visible : Visibility.Collapsed;
        ShowServers();
        // What was decided before the question is not asked again.
        foreach (var param in question.Offer.Params.Where(p => !question.Params.ContainsKey(p.Id))) Fields.Children.Add(Field(param));
        Fields.Visibility = Fields.Children.Count > 0 ? Visibility.Visible : Visibility.Collapsed;
        // Enter must not restart a server by accident.
        if (question.Offer.Confirm is not null) DefaultButton = ContentDialogButton.Close;
        Runs.Expanding += (_, _) => Preview();
        Check();
    }

    /// <summary>Each by its name and where it belongs: nobody shall take one for another.</summary>
    private void ShowServers()
    {
        const int most = 12;
        Servers.Children.Clear();
        foreach (var name in question.Servers.Take(most))
        {
            var server = main.Model.Server(name);
            Servers.Children.Add(Pane.Line(name, string.Join(", ", new[] { server?.Group, server?.Doing }.Where(t => !string.IsNullOrEmpty(t))), "", new Controls.StatusSign { Health = server?.Health ?? Health.Pending }));
        }
        if (question.Servers.Count > most) Servers.Children.Add(Pane.Words($"and {question.Servers.Count - most} more"));
    }

    public void Redraw()
    {
        ShowServers();
        foreach (var words in Commands.Children.OfType<TextBlock>().Where(w => w.FontWeight.Weight < 400)) words.Foreground = Controls.Paint.Brush("InkText");
    }

    /// <summary>The question with its answers.</summary>
    public JobQuestion Answered => question with { Params = values.Where(v => v.Value.Length > 0).ToDictionary() };

    private void Set(string id, string value)
    {
        values[id] = value.Trim();
        Check();
    }

    private bool IsWhole => question.Offer.Params.All(p => p.Optional || values.GetValueOrDefault(p.Id, "").Length > 0);

    private void Check()
    {
        IsPrimaryButtonEnabled = IsWhole;
        Preview();
    }

    private int asked;

    /// <summary>Asks what would run, once all is filled in. An older Fleet does not know, and then nothing is said about it.</summary>
    private async void Preview()
    {
        var mine = ++asked;
        if (!IsWhole) { Runs.Visibility = Visibility.Collapsed; return; }
        await Task.Delay(200); // somebody is typing
        if (mine != asked) return;
        var commands = await main.Model.Jobs.Preview(Answered);
        if (mine != asked) return;
        Runs.Visibility = commands is { Count: > 0 } ? Visibility.Visible : Visibility.Collapsed;
        Commands.Children.Clear();
        foreach (var command in commands ?? [])
        {
            // With one command for all there is nothing to tell apart.
            if (commands!.Count > 1) Commands.Children.Add(new TextBlock { Text = $"{command.System}: {Wording.Where(command.Servers, main.Model.Servers)}", Style = Controls.Paint.Style("Quiet"), TextWrapping = TextWrapping.Wrap });
            Commands.Children.Add(Pane.Code(command.Command));
        }
    }

    /// <summary>For the pictures.</summary>
    internal void Unfold() => Runs.IsExpanded = true;

    private FrameworkElement Field(OfferParam param)
    {
        if (param.Kind is not ("service" or "choice"))
        {
            var box = new TextBox { PlaceholderText = param.Kind switch { "port" => "443", "path" => "/var", _ => "" }, IsSpellCheckEnabled = false, HorizontalAlignment = HorizontalAlignment.Left, Width = param.Kind == "port" ? 140 : 320 };
            AutomationProperties.SetName(box, param.Title);
            box.TextChanged += (_, _) => Set(param.Id, box.Text);
            return Pane.Field(param.Title, box);
        }
        var list = new ComboBox { PlaceholderText = "Choose", MinWidth = 260, FocusVisualMargin = default };
        AutomationProperties.SetName(list, param.Title);
        list.SelectionChanged += (_, _) => Set(param.Id, (list.SelectedItem as ComboBoxItem)?.Tag as string ?? "");
        foreach (var choice in param.Choices) list.Items.Add(new ComboBoxItem { Content = choice.Title, Tag = choice.Id });
        if (param.Kind == "service") Fill(list);
        return Pane.Field(param.Title, list);
    }

    /// <summary>The services of the first server; those that matter come first.</summary>
    private async void Fill(ComboBox list)
    {
        IReadOnlyList<Api.Service> services = [];
        if (main.Model.IsDemo) services = Demo.Services(question.Servers[0]);
        else
        {
            list.PlaceholderText = $"Asking {question.Servers[0]}";
            try { services = (await main.Model.Client!.Services(question.Servers[0])).Items; }
            catch (FleetError problem) { About.Text = problem.Message; About.Visibility = Visibility.Visible; }
            list.PlaceholderText = services.Count > 0 ? "Choose" : "No services were found";
        }
        foreach (var service in services.OrderBy(s => !Known.Matters(s)).ThenBy(s => s.Title, StringComparer.CurrentCultureIgnoreCase))
            list.Items.Add(new ComboBoxItem { Content = Known.Unit(service.Name), Tag = service.Name });
    }
}
