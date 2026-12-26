// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Cenvero / Shubhdeep Singh

namespace Fleet.App.Views;

/// <summary>Asks for what a job needs, and for a yes when it has consequences.</summary>
public sealed partial class JobDialog : ContentDialog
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
        var (title, verb, glyph) = question.Offer.Id switch
        {
            "restart" => ($"Restart {place}?", "Restart", "\uE777"),
            "install-updates" => ($"Install updates on {place}?", "Install", "\uE896"),
            "service" when question.Params.TryGetValue("unit", out var unit) => ($"{action} {Known.Service(unit)} on {place}?", action, "\uE9F5"),
            "service" => ($"{action} a service on {place}", action, "\uE9F5"),
            "open-port" => ($"Open a port on {place}", "Open", "\uE968"),
            "close-port" => ($"Close port {question.Params.GetValueOrDefault("port")} on {place}?", "Close", "\uE968"),
            _ => ($"{question.Offer.Title} on {place}", "Go", "\uE945"),
        };
        (TitleText.Text, PrimaryButtonText, Sign.Glyph) = (title, verb, glyph);
        About.Text = question.Rule ?? question.Offer.Confirm ?? question.Offer.About ?? "";
        About.Visibility = About.Text.Length > 0 ? Visibility.Visible : Visibility.Collapsed;
        if (question.Servers.Count > 1)
        {
            Servers.Visibility = Visibility.Visible;
            ServerMenu.Chips(Servers, question.Servers, open: null);
        }
        // What was decided before the question is not asked again.
        foreach (var param in question.Offer.Params.Where(p => !question.Params.ContainsKey(p.Id))) Fields.Children.Add(Field(param));
        Fields.Visibility = Fields.Children.Count > 0 ? Visibility.Visible : Visibility.Collapsed;
        // Enter must not restart a server by accident.
        if (question.Offer.Confirm is not null) DefaultButton = ContentDialogButton.Close;
        Check();
    }

    /// <summary>The question with its answers.</summary>
    public JobQuestion Answered => question with { Params = values.Where(v => v.Value.Length > 0).ToDictionary() };

    private void Set(string id, string value)
    {
        values[id] = value.Trim();
        Check();
    }

    private void Check() => IsPrimaryButtonEnabled = question.Offer.Params.All(p => p.Optional || values.GetValueOrDefault(p.Id, "").Length > 0);

    private FrameworkElement Field(OfferParam param)
    {
        if (param.Kind is not ("service" or "choice"))
        {
            var box = new TextBox { Header = param.Title, PlaceholderText = param.Kind switch { "port" => "443", "path" => "/var", _ => "" }, IsSpellCheckEnabled = false, HorizontalAlignment = HorizontalAlignment.Left, Width = param.Kind == "port" ? 140 : 320 };
            box.TextChanged += (_, _) => Set(param.Id, box.Text);
            return box;
        }
        var list = new ComboBox { Header = param.Title, PlaceholderText = "Choose", MinWidth = 320 };
        list.SelectionChanged += (_, _) => Set(param.Id, (list.SelectedItem as ComboBoxItem)?.Tag as string ?? "");
        foreach (var choice in param.Choices) list.Items.Add(new ComboBoxItem { Content = choice.Title, Tag = choice.Id });
        if (param.Kind == "service") Fill(list);
        return list;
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
            list.Items.Add(new ComboBoxItem { Content = service.Title, Tag = service.Name });
    }
}
